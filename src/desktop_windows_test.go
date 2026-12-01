package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestThemePersistsBesideExecutable(t *testing.T) {
	path, err := settingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Test expects an empty settings location: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })
	d := desktop{theme: "system"}
	req := uiRequest{Op: "saveSettings"}
	req.Args.Model, req.Args.Theme = defaultModel, "dark"
	if _, err := d.dispatch(req); err != nil {
		t.Fatal(err)
	}
	if d.theme != "dark" {
		t.Fatal("Theme did not change")
	}
	cfg, err := readSettings()
	if err != nil || cfg.Theme != "dark" || cfg.Model != "" || cfg.AccessToken != "" || len(cfg.ProtectedToken) != 0 {
		t.Fatalf("Unexpected settings for a theme-only change: %+v, %v", cfg, err)
	}
}

func TestLegacyCredentialMigration(t *testing.T) {
	path, err := settingsPath()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Expected an empty test settings location: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })
	encrypted, err := protect([]byte(testToken), false)
	if err != nil {
		t.Fatal(err)
	}
	old, err := json.Marshal(settings{ProtectedToken: encrypted, Model: defaultModel, Theme: "dark"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, old, 0600); err != nil {
		t.Fatal(err)
	}
	if token, err := loadToken(); err != nil || token != testToken {
		t.Fatal("Could not read the old encrypted token")
	}
	if err := saveSettings("", defaultModel, "dark"); err != nil {
		t.Fatal(err)
	}
	cfg, err := readSettings()
	if err != nil || cfg.AccessToken != testToken || len(cfg.ProtectedToken) != 0 {
		t.Fatal("Saving settings did not migrate the token")
	}
}

func TestDesktopQueueAndExport(t *testing.T) {
	root := t.TempDir()
	d := desktop{folder: root, state: desktopState{Rows: []*desktopRow{}}}
	for _, name := range []string{"第10页.png", "第2页.png", "不支持.heic"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("test image"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ids := d.add([]string{root, filepath.Join(root, "第2页.png")})
	if len(ids) != 2 || d.state.Rows[0].Name != "第2页.png" || d.state.Rows[1].Name != "第10页.png" {
		t.Fatal("Queue did not sort and deduplicate inputs")
	}
	d.reorder([]int{ids[1]}, -1)
	for _, row := range d.state.Rows {
		row.HasText = true
		row.result = result{File: row.path, Markdown: "# " + row.Name}
	}
	req := uiRequest{Op: "export"}
	req.Args.IDs = ids
	if _, err := d.dispatch(req); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "exports")
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("Unexpected export contents: %v %v", entries, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	first, second := strings.Index(string(data), "# 第10页.png"), strings.Index(string(data), "# 第2页.png")
	if first < 0 || second <= first {
		t.Fatal("Export did not preserve display order")
	}
}
