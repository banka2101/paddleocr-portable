package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const testToken = "a12345b67890c12345d67890e12345f67890abcde"

func TestCredentialImport(t *testing.T) {
	for _, sample := range []string{
		testToken,
		`JOB_URL = "https://paddleocr.aistudio-app.com/api/v2/ocr/jobs"
TOKEN = "` + testToken + `"
headers = {"Authorization": f"Bearer {TOKEN}"}`,
		`{\"env\":{\"PADDLEOCR_MCP_AISTUDIO_ACCESS_TOKEN\":\"` + testToken + `\"}}`,
		`{"mcpServers":{"paddleocr":{"headers":{"Authorization":"Bearer ` + testToken + `"}}}}`,
		`["--aistudio_access_token", "` + testToken + `"]`,
		`curl -H 'Authorization: token ` + testToken + `' https://example.com`,
	} {
		token, err := extractToken(sample)
		if token != testToken || err != nil {
			t.Fatalf("Credential was not recognized: %v", err)
		}
	}
	for _, sample := range []string{
		`TOKEN = "<your-access-token>"`,
		`PADDLEOCR_ACCESS_TOKEN = "your-access-token"`,
		`https://aistudio.baidu.com/account/accessToken`,
		`Bearer authentication is optional`,
	} {
		if _, err := extractToken(sample); !errors.Is(err, errNoToken) {
			t.Fatalf("Expected invalid credential: %v", err)
		}
	}
	if _, err := extractToken(`TOKEN="` + testToken + "\"\nBearer 123456789abcd"); !errors.Is(err, errManyTokens) {
		t.Fatalf("Expected ambiguous credential: %v", err)
	}
}

type mockTransport func(*http.Request) (*http.Response, error)

func (mock mockTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return mock(req)
}

func reply(code int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestBatchEndToEnd(t *testing.T) {
	dir := t.TempDir()
	names := []string{"第2页.jpg", "第10页.jpg", "第11页.jpg"}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	paths, err := directoryFiles(dir)
	if err != nil || len(paths) != len(names) {
		t.Fatal(paths, err)
	}
	for i, path := range paths {
		if filepath.Base(path) != names[i] {
			t.Fatal("Wrong filename order", paths)
		}
	}
	var mu sync.Mutex
	polls := map[string]int{}
	client := &http.Client{Transport: mockTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "results.test" {
			if req.Header.Get("Authorization") != "" {
				t.Error("Credential was passed to the result host")
			}
			name := strings.TrimPrefix(req.URL.Path, "/")
			jsonLine := `{"result":{"layoutParsingResults":[{"markdown":{"text":"# %s\n\n| A | B |\n|---|---|\n| 1 | 2 |"}}]}}`
			return reply(200, fmt.Sprintf(jsonLine, name)+"\n\n"+fmt.Sprintf(jsonLine, "续页"))
		}
		if req.Header.Get("Authorization") != "Bearer "+testToken {
			t.Error("Missing API authorization")
		}
		if req.Method == http.MethodPost {
			defer req.Body.Close()
			if req.ContentLength <= 0 {
				t.Error("Missing upload length")
			}
			if err := req.ParseMultipartForm(1 << 20); err != nil {
				return nil, err
			}
			defer req.MultipartForm.RemoveAll()
			if req.FormValue("model") != "PaddleOCR-VL-Test" {
				t.Error("Wrong OCR model")
			}
			var opts options
			if err := json.Unmarshal([]byte(req.FormValue("optionalPayload")), &opts); err != nil || !opts.Orientation || !opts.Unwarp || opts.ReturnImages {
				t.Error("Wrong OCR options", err, opts)
			}
			file, h, err := req.FormFile("file")
			if err != nil {
				return nil, err
			}
			defer file.Close()
			data, err := io.ReadAll(file)
			if err != nil || string(data) != h.Filename {
				t.Error("Wrong multipart file", err, h.Filename)
			}
			id, _ := json.Marshal(h.Filename)
			return reply(200, `{"data":{"jobId":`+string(id)+`,"state":"pending"}}`)
		}
		name := filepath.Base(req.URL.Path)
		mu.Lock()
		polls[name]++
		count := polls[name]
		mu.Unlock()
		if name == names[2] {
			return reply(200, `{"data":{"state":"failed","errorMsg":"坏文件"}}`)
		}
		if count == 1 {
			return reply(429, `{"errorMsg":"Patience"}`)
		}
		if count == 2 {
			return reply(200, `{"data":{"state":"running","extractProgress":{"totalPages":1,"extractedPages":0}}}`)
		}
		return reply(200, fmt.Sprintf(`{"data":{"state":"done","resultUrl":{"jsonUrl":"https://results.test/%s"}}}`, name))
	})}
	s := service{jobs: "https://api.test/jobs", jobClient: client, resultClient: client, pollInterval: time.Millisecond, fileTimeout: 2 * time.Second}
	items := s.batch(context.Background(), paths, testToken, options{Orientation: true, Unwarp: true, Model: "PaddleOCR-VL-Test"}, 2, nil, nil)
	if len(items) != 3 || items[0].Error != "" || items[1].Error != "" || !strings.Contains(items[2].Error, "坏文件") {
		t.Fatalf("Unexpected results %+v", items)
	}
	md := combinedMarkdown(items)
	two, ten := strings.Index(md, "# 第2页"), strings.Index(md, "# 第10页")
	if two == -1 || ten <= two || !strings.Contains(md, "| 1 | 2 |") || !strings.Contains(md, "# 续页") || strings.Contains(md, "第11页") {
		t.Fatal("Unexpected Markdown", md)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	items = s.batch(ctx, paths, testToken, options{}, 2, nil, nil)
	for _, item := range items {
		if item.Error != "已停止等待" {
			t.Fatal("Cancellation was not reported", item)
		}
	}
}
