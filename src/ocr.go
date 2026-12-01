package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const officialJobs = "https://paddleocr.aistudio-app.com/api/v2/ocr/jobs"

type options struct {
	Model        string `json:"-"`
	Orientation  bool   `json:"useDocOrientationClassify"`
	Unwarp       bool   `json:"useDocUnwarping"`
	Charts       bool   `json:"useChartRecognition"`
	Visualize    bool   `json:"visualize"`
	ReturnImages bool   `json:"returnMarkdownImages"`
}

type result struct {
	File     string `json:"file"`
	Markdown string `json:"markdown,omitempty"`
	Error    string `json:"error,omitempty"`
}

type service struct {
	jobs         string
	jobClient    *http.Client
	resultClient *http.Client
	pollInterval time.Duration
	fileTimeout  time.Duration
}

func newService() service {
	return service{
		jobs: officialJobs,
		jobClient: &http.Client{
			Timeout:       120 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		resultClient: &http.Client{
			Timeout: 120 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if req.URL.Scheme != "https" || len(via) >= 5 {
					return http.ErrUseLastResponse
				}
				return nil
			},
		},
		pollInterval: 5 * time.Second,
		fileTimeout:  10 * time.Minute,
	}
}

var formats = map[string]string{
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png",
	".webp": "image/webp", ".bmp": "image/bmp", ".tif": "image/tiff",
	".tiff": "image/tiff", ".pdf": "application/pdf",
}

func supportedFile(path string) bool {
	return formats[strings.ToLower(filepath.Ext(path))] != ""
}

func directoryFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, entry := range entries {
		if entry.Type().IsRegular() && supportedFile(entry.Name()) {
			paths = append(paths, filepath.Join(dir, entry.Name()))
		}
	}
	sort.SliceStable(paths, func(i, j int) bool { return naturalLess(filepath.Base(paths[i]), filepath.Base(paths[j])) })
	return paths, nil
}

var naturalParts = regexp.MustCompile(`[0-9]+|[^0-9]+`)

func naturalLess(a, b string) bool {
	left := naturalParts.FindAllString(strings.ToLower(a), -1)
	right := naturalParts.FindAllString(strings.ToLower(b), -1)
	for i := 0; i < len(left) && i < len(right); i++ {
		x, y := left[i], right[i]
		if x == y {
			continue
		}
		if x[0] >= '0' && x[0] <= '9' && y[0] >= '0' && y[0] <= '9' {
			nx, ny := strings.TrimLeft(x, "0"), strings.TrimLeft(y, "0")
			if len(nx) != len(ny) {
				return len(nx) < len(ny)
			}
			if nx != ny {
				return nx < ny
			}
			if len(x) != len(y) {
				return len(x) < len(y)
			}
		}
		return x < y
	}
	if len(left) != len(right) {
		return len(left) < len(right)
	}
	return a < b
}

func (s service) batch(ctx context.Context, paths []string, token string, opts options, workers int, status func(int, string), completed func(int, result)) []result {
	results := make([]result, len(paths))
	queue := make(chan int)
	var wg sync.WaitGroup
	for i := 0; i < min(workers, len(paths)); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range queue {
				var md string
				err := ctx.Err()
				if err == nil {
					md, err = s.recognize(ctx, paths[index], token, opts, func(state string) {
						if status != nil {
							status(index, state)
						}
					})
				}
				results[index] = result{File: paths[index], Markdown: md}
				if err != nil {
					results[index].Error = safeError(err, token)
				}
				if completed != nil {
					completed(index, results[index])
				}
			}
		}()
	}
	for index := range paths {
		queue <- index
	}
	close(queue)
	wg.Wait()
	return results
}

func safeError(err error, token string) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "已停止等待"
	case errors.Is(err, context.DeadlineExceeded):
		return "等待超时"
	}
	message := err.Error()
	if token != "" {
		message = strings.ReplaceAll(message, token, "[已隐藏]")
	}
	return message
}

type jobData struct {
	ID     string `json:"jobId"`
	State  string `json:"state"`
	Error  string `json:"errorMsg"`
	Result struct {
		JSON string `json:"jsonUrl"`
	} `json:"resultUrl"`
	Progress struct {
		Total     json.RawMessage `json:"totalPages"`
		Extracted json.RawMessage `json:"extractedPages"`
	} `json:"extractProgress"`
}

func pageCount(raw json.RawMessage) int {
	n, _ := strconv.Atoi(strings.Trim(string(raw), `" `))
	return n
}

type apiError struct {
	status  int
	message string
}

func (e *apiError) Error() string { return fmt.Sprintf("百度 API HTTP %d：%s", e.status, e.message) }

func (s service) recognize(ctx context.Context, path, token string, opts options, status func(string)) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, s.fileTimeout)
	defer cancel()
	status("上传中")
	job, err := s.submit(ctx, path, token, opts)
	if err != nil {
		return "", err
	}
	if job.ID == "" {
		return "", errors.New("百度未返回任务编号")
	}
	failures := 0
	for {
		state := strings.ToLower(job.State)
		switch state {
		case "", "pending", "queued":
			status("排队中")
		case "running":
			if total := pageCount(job.Progress.Total); total > 0 {
				status(fmt.Sprintf("识别中 %d/%d", pageCount(job.Progress.Extracted), total))
			} else {
				status("识别中")
			}
		case "done", "succeeded":
			status("读取 Markdown")
			return s.download(ctx, job.Result.JSON)
		case "failed", "canceled", "cancelled":
			reason := strings.TrimSpace(job.Error)
			if reason == "" {
				reason = "请检查图片后重试"
			}
			return "", fmt.Errorf("百度识别任务失败：%s", reason)
		default:
			return "", fmt.Errorf("百度返回未知任务状态：%s", state)
		}
		delay := s.pollInterval * time.Duration(1<<failures)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "", ctx.Err()
		case <-timer.C:
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.jobs+"/"+url.PathEscape(job.ID), nil)
		if err != nil {
			return "", err
		}
		updated, err := s.readJob(req, token)
		if err != nil {
			var api *apiError
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			if failures < 3 && (!errors.As(err, &api) || api.status == 429 || api.status >= 500) {
				failures++
				continue
			}
			return "", err
		}
		failures = 0
		if updated.ID == "" {
			updated.ID = job.ID
		}
		job = updated
	}
}

func (s service) submit(ctx context.Context, path, token string, opts options) (jobData, error) {
	contentType := formats[strings.ToLower(filepath.Ext(path))]
	if contentType == "" {
		return jobData{}, errors.New("不支持此格式。请转存为 JPG、PNG、WEBP、BMP、TIFF 或 PDF")
	}
	file, err := os.Open(path)
	if err != nil {
		return jobData{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return jobData{}, err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return jobData{}, errors.New("图片为空或路径不是普通文件")
	}
	meta, _ := json.Marshal(opts)
	header := textproto.MIMEHeader{}
	name := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\r", "_", "\n", "_").Replace(filepath.Base(path))
	header.Set("Content-Disposition", `form-data; name="file"; filename="`+name+`"`)
	header.Set("Content-Type", contentType)

	// The API accepts multipart data with Content-Length. Compute framing once without reading the file.
	var prefix strings.Builder
	framing := multipart.NewWriter(&prefix)
	model, err := resolveModel(opts.Model)
	if err != nil {
		return jobData{}, err
	}
	if err := framing.WriteField("model", model); err != nil {
		return jobData{}, err
	}
	if err := framing.WriteField("optionalPayload", string(meta)); err != nil {
		return jobData{}, err
	}
	if _, err := framing.CreatePart(header); err != nil {
		return jobData{}, err
	}
	beforeFile := prefix.Len()
	if err := framing.Close(); err != nil {
		return jobData{}, err
	}
	framed := prefix.String()
	body := io.MultiReader(strings.NewReader(framed[:beforeFile]), io.LimitReader(file, info.Size()), strings.NewReader(framed[beforeFile:]))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.jobs, body)
	if err != nil {
		return jobData{}, err
	}
	req.Header.Set("Content-Type", framing.FormDataContentType())
	req.ContentLength = int64(len(framed)) + info.Size()
	return s.readJob(req, token)
}

func (s service) readJob(req *http.Request, token string) (jobData, error) {
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	resp, err := s.jobClient.Do(req)
	if err != nil {
		if req.Context().Err() != nil {
			return jobData{}, req.Context().Err()
		}
		return jobData{}, fmt.Errorf("连接百度 API 失败：%w", err)
	}
	defer resp.Body.Close()
	var wrapper struct {
		Data      jobData         `json:"data"`
		Code      json.RawMessage `json:"code"`
		ErrorCode json.RawMessage `json:"errorCode"`
		Msg       string          `json:"msg"`
		ErrorMsg  string          `json:"errorMsg"`
		Message   string          `json:"message"`
	}
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&wrapper)
	message := wrapper.Data.Error
	if message == "" {
		message = wrapper.ErrorMsg
	}
	if message == "" {
		message = wrapper.Msg
	}
	if message == "" {
		message = wrapper.Message
	}
	code := strings.Trim(string(wrapper.Code), `" `)
	if code == "" {
		code = strings.Trim(string(wrapper.ErrorCode), `" `)
	}
	if code == "12001" {
		message = "已达到百度 AI Studio 的每日页数上限"
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		switch resp.StatusCode {
		case 401, 403:
			if code != "12001" {
				message = "令牌无效、已过期或没有权限，请检查 AI Studio 令牌"
			}
		case 413:
			message = "文件超过百度接口的上传大小限制"
		case 429:
			message = "请求过多或用量已达上限，稍后重试"
		}
		if message == "" {
			message = http.StatusText(resp.StatusCode)
		}
		return jobData{}, &apiError{resp.StatusCode, message}
	}
	if decodeErr != nil {
		return jobData{}, errors.New("百度 API 返回的 JSON 无法读取")
	}
	if code != "" && code != "0" && code != "null" {
		if code == "11003" && wrapper.Data.State == "failed" {
			return wrapper.Data, nil
		}
		if message == "" {
			message = "百度返回错误码 " + code
		}
		return jobData{}, &apiError{resp.StatusCode, message}
	}
	return wrapper.Data, nil
}

func (s service) download(ctx context.Context, rawURL string) (string, error) {
	target, err := url.Parse(rawURL)
	if err != nil || target.Scheme != "https" || target.Host == "" || target.User != nil {
		return "", errors.New("百度未返回有效的 HTTPS 结果地址")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return "", errors.New("百度返回的结果地址无效")
	}
	resp, err := s.resultClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("下载百度识别结果失败")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("下载百度结果失败（HTTP %d）", resp.StatusCode)
	}
	return readMarkdown(resp.Body)
}

func readMarkdown(reader io.Reader) (string, error) {
	const maxResultBytes = 128 << 20
	limited := &io.LimitedReader{R: reader, N: maxResultBytes + 1}
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 64<<10), 32<<20)
	var pages []string
	lines := 0
	for scanner.Scan() {
		line := strings.TrimSpace(strings.TrimPrefix(scanner.Text(), "\uFEFF"))
		if line == "" {
			continue
		}
		lines++
		var record struct {
			Result struct {
				Pages []struct {
					Markdown struct {
						Text *string `json:"text"`
					} `json:"markdown"`
				} `json:"layoutParsingResults"`
			} `json:"result"`
			ErrorMsg string `json:"errorMsg"`
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			return "", fmt.Errorf("百度结果第 %d 行不是有效的 JSON", lines)
		}
		if len(record.Result.Pages) == 0 {
			if record.ErrorMsg != "" {
				return "", errors.New(record.ErrorMsg)
			}
			return "", fmt.Errorf("百度结果第 %d 行缺少版面解析数据", lines)
		}
		for _, page := range record.Result.Pages {
			if page.Markdown.Text == nil {
				return "", errors.New("百度结果缺少 Markdown 正文")
			}
			pages = append(pages, *page.Markdown.Text)
		}
	}
	if scanner.Err() != nil || limited.N == 0 {
		return "", errors.New("百度结果读取中断或超过单文件结果大小限制")
	}
	md := strings.Join(pages, "\n\n")
	if strings.TrimSpace(md) == "" {
		return "", errors.New("未识别到可导出的文字")
	}
	return md, nil
}

func combinedMarkdown(results []result) string {
	var b strings.Builder
	success := 0
	for _, item := range results {
		if item.Error == "" && item.Markdown != "" {
			success++
		}
	}
	for _, item := range results {
		if item.Error != "" || item.Markdown == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		if success > 1 {
			name := strings.NewReplacer("--", "—", "<", "‹", ">", "›", "\n", " ", "\r", " ").Replace(filepath.Base(item.File))
			fmt.Fprintf(&b, "<!-- %s -->\n\n", name)
		}
		b.WriteString(item.Markdown)
	}
	return b.String()
}
