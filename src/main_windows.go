package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
)

const usage = `飞桨批量 OCR · Windows 便携版

双击 PaddleOCR.exe 打开桌面窗口，同一个 EXE 支持以下命令。

  PaddleOCR.exe ocr [选项] 文件 [更多文件 ...]
  PaddleOCR.exe ocr --dir 文件夹 [--out 输出文件]
  PaddleOCR.exe auth import   从标准输入导入百度示例或令牌
  PaddleOCR.exe auth status   查看是否已配置令牌
  PaddleOCR.exe --help

OCR 选项，请放在文件路径之前。
  --dir 路径      按自然文件名顺序读取文件夹中的支持文件。
                  可重复使用，显式文件按参数顺序追加。
  --format md|json
                  输出 Markdown（默认）或包含逐文件结果和错误的 JSON。
  --out 路径      将 UTF-8 结果保存到文件，省略时写到标准输出。
  --workers 数量  同时上传的文件数，支持 1–4，默认 2。
  --model 模型名  覆盖本次调用的百度 API 模型名。
  --orientation   云端页面方向纠正，默认开启，可用 =false 关闭。
  --unwarp        开启云端页面展平。
  --charts        开启图表识别。

环境变量 PADDLEOCR_ACCESS_TOKEN 可覆盖当前进程使用的已保存令牌。
退出码 0 表示全部成功，1 表示全部失败或配置、输出错误，
2 表示参数错误，3 表示部分成功。诊断信息写到标准错误。
`

type directories []string

func (d *directories) String() string { return strings.Join(*d, ", ") }
func (d *directories) Set(value string) error {
	*d = append(*d, value)
	return nil
}

func cli(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	switch args[0] {
	case "--help", "-h", "help":
		fmt.Fprint(stdout, usage)
		return 0
	case "auth":
		return authCLI(args[1:], stdin, stdout, stderr)
	case "ocr":
		return ocrCLI(args[1:], stdout, stderr)
	default:
		fmt.Fprintln(stderr, "未知命令。使用 --help 查看用法。")
		return 2
	}
}

func authCLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, "用法：PaddleOCR.exe auth import 或 auth status")
		return 2
	}
	switch args[0] {
	case "import":
		const maxPaste = 2 << 20
		data, err := io.ReadAll(io.LimitReader(stdin, maxPaste+1))
		if err != nil || len(data) > maxPaste {
			fmt.Fprintln(stderr, "无法读取配置文本，或文本超过 2 MiB")
			return 1
		}
		token, err := extractToken(string(data))
		clear(data)
		if err == nil {
			err = saveToken(token)
		}
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprintln(stdout, "已保存令牌 "+maskToken(token))
		return 0
	case "status":
		token, err := configuredToken()
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if token == "" {
			fmt.Fprintln(stderr, "尚未配置令牌")
			return 1
		}
		fmt.Fprintln(stdout, "已配置令牌 "+maskToken(token))
		return 0
	default:
		fmt.Fprintln(stderr, "用法：PaddleOCR.exe auth import 或 auth status")
		return 2
	}
}

func configuredToken() (string, error) {
	if fromEnv := strings.TrimSpace(os.Getenv(tokenEnv)); fromEnv != "" {
		if !validToken(fromEnv) {
			return "", fmt.Errorf("%s 未包含有效令牌", tokenEnv)
		}
		return fromEnv, nil
	}
	return loadToken()
}

func ocrCLI(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("ocr", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, usage) }
	var dirs directories
	flags.Var(&dirs, "dir", "input folder")
	format := flags.String("format", "md", "md or json")
	out := flags.String("out", "", "output path")
	workers := flags.Int("workers", 2, "number of workers")
	model := flags.String("model", "", "Baidu API model name")
	opts := options{Orientation: true}
	flags.BoolVar(&opts.Orientation, "orientation", true, "detect page direction")
	flags.BoolVar(&opts.Unwarp, "unwarp", false, "unwarp curved pages")
	flags.BoolVar(&opts.Charts, "charts", false, "recognize charts")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if (*format != "md" && *format != "json") || *workers < 1 || *workers > 4 {
		fmt.Fprintln(stderr, "--format 仅支持 md 或 json，--workers 必须为 1–4")
		return 2
	}
	var paths []string
	for _, dir := range dirs {
		found, err := directoryFiles(dir)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		paths = append(paths, found...)
	}
	paths = append(paths, flags.Args()...)
	if len(paths) == 0 {
		fmt.Fprintln(stderr, "请提供至少一个文件，或使用 --dir 指定图片文件夹")
		return 2
	}
	if *out != "" {
		if err := checkOutputPath(*out, paths); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	}
	token, err := configuredToken()
	if err != nil || token == "" {
		if err != nil {
			fmt.Fprintln(stderr, err)
		} else {
			fmt.Fprintln(stderr, "请先在窗口导入百度 AI Studio 令牌，或设置 "+tokenEnv)
		}
		return 1
	}
	cfg, _ := readSettings()
	opts.Model = strings.TrimSpace(*model)
	if opts.Model == "" {
		opts.Model = cfg.Model
	}
	if _, err := resolveModel(opts.Model); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	results := newService().batch(ctx, paths, token, opts, *workers, nil, nil)
	failed := 0
	for _, item := range results {
		if item.Error != "" {
			failed++
			fmt.Fprintf(stderr, "%s：%s\n", item.File, item.Error)
		}
	}
	data := []byte(combinedMarkdown(results))
	if *format == "json" {
		data, err = json.MarshalIndent(results, "", "  ")
		data = append(data, '\n')
	}
	if err == nil {
		switch {
		case *out == "":
			_, err = stdout.Write(data)
		case *format == "json" || failed < len(results):
			err = writeAtomic(*out, data)
		}
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	switch {
	case failed == len(results):
		return 1
	case failed > 0:
		return 3
	default:
		return 0
	}
}

func checkOutputPath(path string, input []string) error {
	cfg, err := settingsPath()
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dest, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	destStat, _ := os.Stat(dest)
	for _, original := range append([]string{cfg, exe}, input...) {
		abs, err := filepath.Abs(original)
		if err != nil {
			return err
		}
		info, _ := os.Stat(abs)
		if strings.EqualFold(abs, dest) || (destStat != nil && info != nil && os.SameFile(destStat, info)) {
			return errors.New("输出路径不能覆盖输入文件、程序或令牌设置")
		}
	}
	return nil
}

func main() {
	if len(os.Args) > 1 {
		os.Exit(cli(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	runGUI()
}
