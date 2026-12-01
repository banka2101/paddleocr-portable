package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

type desktopRow struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	State    string `json:"state"`
	Kind     string `json:"kind,omitempty"`
	Error    string `json:"error,omitempty"`
	HasText  bool   `json:"hasText"`
	Revision int    `json:"revision"`
	path     string
	result   result
}

type desktopState struct {
	Rows     []*desktopRow `json:"rows"`
	Running  bool          `json:"running"`
	Stopping bool          `json:"stopping"`
	Notice   string        `json:"notice,omitempty"`
}

type desktopEvent struct {
	row     int
	status  string
	item    *result
	summary string
}

type uiRequest struct {
	ID   int    `json:"id"`
	Op   string `json:"op"`
	Args struct {
		IDs         []int  `json:"ids"`
		File        int    `json:"file"`
		Direction   int    `json:"direction"`
		Orientation bool   `json:"orientation"`
		Unwarp      bool   `json:"unwarp"`
		Token       string `json:"token"`
		Model       string `json:"model"`
		Theme       string `json:"theme"`
		Dark        bool   `json:"dark"`
		Snippet     string `json:"snippet"`
	} `json:"args"`
	files []string
}

type desktop struct {
	hwnd, controller, view   uintptr
	folder, html, startError string
	state                    desktopState
	nextID                   int
	cancel                   context.CancelFunc
	events                   chan desktopEvent
	closing                  chan struct{}
	requests                 []uiRequest
	handlers                 []*comHandler
	pageReady                bool
	theme                    string
}

func (d *desktop) dispatch(req uiRequest) (any, error) {
	switch req.Op {
	case "ready":
		d.pageReady = true
		d.refresh("")
		if token, _ := configuredToken(); token == "" {
			d.refresh("请在设置中填写百度 AI Studio 访问令牌")
		}
		return nil, nil
	case "settings":
		cfg, _ := readSettings()
		token, err := loadToken()
		status := "使用百度 AI Studio 账户中的访问令牌"
		switch {
		case err != nil:
			status = err.Error()
		case token != "":
			status = "已读取保存的令牌"
		case validToken(strings.TrimSpace(os.Getenv(tokenEnv))):
			status = "当前会话已通过环境变量提供令牌"
		}
		displayModel := cfg.Model
		if displayModel == "" {
			displayModel = defaultModel
		}
		return map[string]string{
			"model": displayModel, "theme": d.theme, "status": status,
			"token":        token,
			"agentCommand": d.agentCommand(),
		}, nil
	case "saveSettings":
		theme := normalizeTheme(req.Args.Theme)
		if theme != req.Args.Theme {
			return nil, errors.New("请选择有效的外观主题")
		}
		if err := saveSettings(req.Args.Token, req.Args.Model, theme); err != nil {
			return nil, err
		}
		d.theme = theme
		return nil, nil
	case "windowTheme":
		setWindowTheme(d.hwnd, req.Args.Dark)
		return nil, nil
	case "importSnippet":
		return extractToken(req.Args.Snippet)
	case "copyAgentCommand":
		return nil, copyClipboard(d.hwnd, d.agentCommand())
	case "tokenLink":
		return nil, openLocation(d.hwnd, "https://aistudio.baidu.com/account/accessToken")
	case "files", "folder", "drop":
		if d.state.Running {
			return nil, errors.New("请等待当前批次完成")
		}
		paths := req.files
		var err error
		if req.Op == "files" {
			paths, err = pickFiles(d.hwnd)
		} else if req.Op == "folder" {
			var folder string
			folder, err = pickFolder(d.hwnd)
			if err == nil && folder != "" {
				paths = []string{folder}
			}
		}
		if err != nil {
			return nil, err
		}
		if len(paths) == 0 {
			if req.Op == "drop" {
				return nil, errors.New("无法读取拖入的文件，请使用添加文件或文件夹")
			}
			return []int{}, nil
		}
		ids := d.add(paths)
		return ids, nil
	case "reorder":
		if d.state.Running {
			return nil, errors.New("识别期间可以查看和复制结果")
		}
		d.reorder(req.Args.IDs, req.Args.Direction)
		d.refresh("")
		return nil, nil
	case "run":
		return d.start(req.Args.IDs, options{Orientation: req.Args.Orientation, Unwarp: req.Args.Unwarp})
	case "stop":
		if d.cancel != nil && !d.state.Stopping {
			d.cancel()
			d.state.Stopping = true
			d.refresh("已停止本地等待，已提交的云端任务可能继续运行")
		}
		return nil, nil
	case "preview":
		for _, row := range d.state.Rows {
			if row.ID == req.Args.File && row.HasText {
				const limit = 1 << 20
				content := row.result.Markdown
				if len(content) > limit {
					i := limit
					for !utf8.RuneStart(content[i]) {
						i--
					}
					content = content[:i] + "\n\n[预览到此，复制和导出包含完整内容。]"
				}
				return content, nil
			}
		}
		return nil, errors.New("此文件暂无可预览结果")
	case "copy", "export":
		var items []result
		for _, row := range d.chosen(req.Args.IDs) {
			if row.HasText {
				items = append(items, row.result)
			}
		}
		md := combinedMarkdown(items)
		if md == "" {
			return nil, errors.New("没有可复制或导出的识别结果")
		}
		if req.Op == "copy" {
			err := copyClipboard(d.hwnd, md)
			return "已复制 Markdown", err
		}
		dir, err := appSubdirectory(d.folder, "exports")
		if err != nil {
			return nil, err
		}
		name := "OCR-" + time.Now().Format("20060102-150405.000000000") + ".md"
		err = writeAtomic(filepath.Join(dir, name), []byte(md))
		return "已保存到 exports\\" + name, err
	case "exports":
		dir, err := appSubdirectory(d.folder, "exports")
		if err != nil {
			return nil, err
		}
		return nil, openLocation(d.hwnd, dir)
	default:
		return nil, errors.New("未知请求")
	}
}

func (d *desktop) agentCommand() string {
	exe, err := os.Executable()
	if err != nil {
		exe = filepath.Join(d.folder, "PaddleOCR.exe")
	}
	return "& '" + strings.ReplaceAll(exe, "'", "''") + "' ocr --dir '.\\待识别' --format json"
}

func appSubdirectory(root, name string) (string, error) {
	dir := filepath.Join(root, name)
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", fmt.Errorf("无法在软件目录创建 %s：%w", name, err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("软件目录中的 %s 必须是普通文件夹", name)
	}
	return dir, nil
}

func (d *desktop) add(input []string) []int {
	var paths []string
	skipped := 0
	for _, path := range input {
		stat, err := os.Stat(path)
		if err != nil {
			skipped++
			continue
		}
		switch {
		case stat.IsDir():
			items, err := directoryFiles(path)
			if err != nil || len(items) == 0 {
				skipped++
				continue
			}
			paths = append(paths, items...)
		case stat.Mode().IsRegular() && supportedFile(path):
			paths = append(paths, path)
		default:
			skipped++
		}
	}
	sort.SliceStable(paths, func(i, j int) bool { return naturalLess(filepath.Base(paths[i]), filepath.Base(paths[j])) })
	seen := make(map[string]bool)
	for _, row := range d.state.Rows {
		seen[strings.ToLower(row.path)] = true
	}
	ids := make([]int, 0, len(paths))
	for _, path := range paths {
		absolute, err := filepath.Abs(path)
		if err != nil {
			skipped++
			continue
		}
		key := strings.ToLower(absolute)
		if seen[key] {
			continue
		}
		d.nextID++
		ids = append(ids, d.nextID)
		d.state.Rows = append(d.state.Rows, &desktopRow{ID: d.nextID, Name: filepath.Base(absolute), State: "待识别", path: absolute})
		seen[key] = true
	}
	notice := fmt.Sprintf("已添加 %d 个文件", len(ids))
	if skipped > 0 {
		notice += fmt.Sprintf(" · 跳过 %d 项，HEIC/HEIF 请先转为 JPG", skipped)
	}
	d.refresh(notice)
	return ids
}

func idSet(ids []int) map[int]bool {
	set := make(map[int]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	return set
}

func (d *desktop) chosen(ids []int) []*desktopRow {
	selected := idSet(ids)
	var rows []*desktopRow
	for _, row := range d.state.Rows {
		if selected[row.ID] {
			rows = append(rows, row)
		}
	}
	return rows
}

func (d *desktop) reorder(ids []int, direction int) {
	selected := idSet(ids)
	rows := d.state.Rows
	switch direction {
	case 0:
		kept := rows[:0]
		for _, row := range rows {
			if !selected[row.ID] {
				kept = append(kept, row)
			}
		}
		clear(rows[len(kept):])
		d.state.Rows = kept
	case -1:
		for i := 1; i < len(rows); i++ {
			if selected[rows[i].ID] && !selected[rows[i-1].ID] {
				rows[i-1], rows[i] = rows[i], rows[i-1]
			}
		}
	case 1:
		for i := len(rows) - 2; i >= 0; i-- {
			if selected[rows[i].ID] && !selected[rows[i+1].ID] {
				rows[i+1], rows[i] = rows[i], rows[i+1]
			}
		}
	}
}

func (d *desktop) start(ids []int, opts options) (string, error) {
	if d.state.Running {
		return "", errors.New("请等待当前批次完成")
	}
	rows := d.chosen(ids)
	if len(rows) == 0 {
		return "", errors.New("请选择要识别的文件")
	}
	token, err := configuredToken()
	if err != nil || token == "" {
		return "needsToken", nil
	}
	cfg, _ := readSettings()
	opts.Model = cfg.Model
	if _, err := resolveModel(opts.Model); err != nil {
		return "", err
	}
	paths := make([]string, len(rows))
	rowIDs := make([]int, len(rows))
	for i, row := range rows {
		paths[i], rowIDs[i] = row.path, row.ID
		row.State, row.Kind, row.Error = "等待上传", "active", ""
	}
	ctx, cancel := context.WithCancel(context.Background())
	d.cancel = cancel
	d.state.Running = true
	d.refresh("正在提交至百度 AI Studio")
	emit := func(event desktopEvent) {
		select {
		case d.events <- event:
		case <-d.closing:
		}
	}
	go func() {
		defer cancel()
		items := newService().batch(ctx, paths, token, opts, 2, func(index int, state string) {
			emit(desktopEvent{row: rowIDs[index], status: state})
		}, func(index int, item result) {
			emit(desktopEvent{row: rowIDs[index], item: &item})
		})
		failed, stopped := 0, 0
		for _, item := range items {
			switch {
			case item.Error == "已停止等待":
				stopped++
			case item.Error != "":
				failed++
			}
		}
		summary := fmt.Sprintf("本批完成 %d 个", len(items)-failed-stopped)
		if failed > 0 {
			summary += fmt.Sprintf(" · 失败 %d 个", failed)
		}
		if stopped > 0 {
			summary += fmt.Sprintf(" · 停止 %d 个", stopped)
		}
		emit(desktopEvent{summary: summary})
	}()
	return "started", nil
}

func (d *desktop) drain() {
	changed := false
	notice := ""
	for {
		select {
		case ev := <-d.events:
			if ev.summary != "" {
				d.state.Running, d.state.Stopping = false, false
				d.cancel = nil
				notice, changed = ev.summary, true
				continue
			}
			for _, row := range d.state.Rows {
				if row.ID != ev.row {
					continue
				}
				if ev.item == nil {
					if row.State != ev.status {
						row.State, changed = ev.status, true
					}
					break
				}
				row.Error = ev.item.Error
				switch {
				case row.Error == "":
					row.State, row.Kind, row.HasText, row.result = "完成", "done", true, *ev.item
					row.Revision++
				case row.Error == "已停止等待":
					row.State, row.Kind = "已停止", ""
				default:
					row.State, row.Kind = "失败", "error"
				}
				changed = true
				break
			}
		default:
			if changed {
				d.refresh(notice)
			}
			return
		}
	}
}

func (d *desktop) refresh(notice string) {
	d.state.Notice = notice
	d.send(map[string]any{"state": d.state})
	d.state.Notice = ""
}
