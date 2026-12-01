package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

const defaultModel = "PaddleOCR-VL-1.6"
const tokenEnv = "PADDLEOCR_ACCESS_TOKEN"

var (
	errNoToken      = errors.New("没有找到有效的百度 AI Studio 令牌。请粘贴带真实令牌的示例，或直接粘贴令牌。")
	errManyTokens   = errors.New("发现多个不同的令牌。请只保留百度 AI Studio 的那个令牌再识别。")
	tokenShape      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._~+/=-]{11,1000}$`)
	modelShape      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$`)
	tokenAssignment = regexp.MustCompile(`(?im)(?:^|[^A-Za-z0-9_-])(?:PADDLEOCR_MCP_AISTUDIO_ACCESS_TOKEN|PADDLEOCR_ACCESS_TOKEN|AISTUDIO_ACCESS_TOKEN|AISTUDIO_TOKEN|AI_STUDIO_ACCESS_TOKEN|ACCESS_TOKEN|API_KEY|TOKEN|APIKEY|accessToken|paddleocrMcpAistudioAccessToken)["']?\s*[:=]\s*["']?([A-Za-z0-9][A-Za-z0-9._~+/=-]{11,1000})(?:["'\s,;}\]]|$)`)
	bearerToken     = regexp.MustCompile(`(?i)\bAuthorization["']?\s*[:=]\s*["']?(?:bearer|token)[ \t]+([A-Za-z0-9][A-Za-z0-9._~+/=-]{11,1000})(?:["'\s,;}\]]|$)`)
	bareBearer      = regexp.MustCompile(`(?im)^\s*["']?(?:bearer|token)[ \t]+([A-Za-z0-9][A-Za-z0-9._~+/=-]{11,1000})["']?[ \t]*\r?$`)
	tokenArgument   = regexp.MustCompile(`(?im)(?:^|[\s"'=])--(?:aistudio[_-]access[_-]token|access[_-]token|token)(?:["']?\s*,\s*|[\s=]+)["']?([A-Za-z0-9][A-Za-z0-9._~+/=-]{11,1000})(?:["'\s,;}\]]|$)`)
)

func validToken(s string) bool {
	if !tokenShape.MatchString(s) {
		return false
	}
	lower := strings.ToLower(s)
	for _, prefix := range []string{"your-", "your_", "example-", "example_", "replace-", "replace_", "paste-", "paste_"} {
		if strings.HasPrefix(lower, prefix) {
			return false
		}
	}
	switch lower {
	case "youraccesstoken", "yourapikey", "yourtokenhere", "token_goes_here", "insert_token_here", "changemeplease", "paddleocr_access_token", "paddleocr_mcp_aistudio_access_token":
		return false
	}
	return strings.Trim(lower, "x0*-_") != ""
}

func extractToken(input string) (string, error) {
	input = strings.NewReplacer(`\"`, `"`, `\'`, `'`, `\n`, "\n", `\r`, "\r", "“", `"`, "”", `"`, "‘", `'`, "’", `'`).Replace(input)
	trimmed := strings.Trim(strings.TrimSpace(input), " \"'`")
	if validToken(trimmed) {
		return trimmed, nil
	}
	candidates := map[string]bool{}
	for _, pattern := range []*regexp.Regexp{tokenAssignment, bearerToken, bareBearer, tokenArgument} {
		for _, match := range pattern.FindAllStringSubmatch(input, -1) {
			if validToken(match[1]) {
				candidates[match[1]] = true
			}
		}
	}
	if len(candidates) > 1 {
		return "", errManyTokens
	}
	for token := range candidates {
		return token, nil
	}
	return "", errNoToken
}

func maskToken(token string) string {
	if len(token) < 12 {
		return "••••"
	}
	return token[:4] + "••••••••" + token[len(token)-4:]
}

type dataBlob struct {
	size uint32
	data *byte
}

var (
	crypt32        = syscall.NewLazyDLL("crypt32.dll")
	kernel32       = syscall.NewLazyDLL("kernel32.dll")
	cryptProtect   = crypt32.NewProc("CryptProtectData")
	cryptUnprotect = crypt32.NewProc("CryptUnprotectData")
	localFree      = kernel32.NewProc("LocalFree")
)

func protect(data []byte, decrypt bool) ([]byte, error) {
	if len(data) == 0 {
		return nil, errors.New("令牌配置为空")
	}
	in := dataBlob{uint32(len(data)), &data[0]}
	var out dataBlob
	proc := cryptProtect
	if decrypt {
		proc = cryptUnprotect
	}
	ok, _, err := proc.Call(uintptr(unsafe.Pointer(&in)), 0, 0, 0, 0, 1, uintptr(unsafe.Pointer(&out)))
	runtime.KeepAlive(data)
	if ok == 0 {
		return nil, err
	}
	buf := unsafe.Slice(out.data, int(out.size))
	result := append([]byte(nil), buf...)
	clear(buf)
	localFree.Call(uintptr(unsafe.Pointer(out.data)))
	return result, nil
}

type settings struct {
	AccessToken    string `json:"accessToken,omitempty"`
	ProtectedToken []byte `json:"protectedToken,omitempty"`
	Model          string `json:"model,omitempty"`
	Theme          string `json:"theme,omitempty"`
}

func settingsPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(exe), "paddleocr.settings.json"), nil
}

func readSettings() (settings, error) {
	path, err := settingsPath()
	if err != nil {
		return settings{}, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return settings{}, nil
	}
	if err != nil {
		return settings{}, err
	}
	var cfg settings
	if json.Unmarshal(data, &cfg) != nil {
		return settings{}, errors.New("设置文件损坏，请重新保存设置")
	}
	return cfg, nil
}

func loadToken() (string, error) {
	cfg, err := readSettings()
	if err != nil {
		return "", err
	}
	return tokenFromSettings(cfg)
}

func tokenFromSettings(cfg settings) (string, error) {
	if cfg.AccessToken != "" {
		if !validToken(cfg.AccessToken) {
			return "", errNoToken
		}
		return cfg.AccessToken, nil
	}
	if len(cfg.ProtectedToken) == 0 {
		return "", nil
	}
	plain, err := protect(cfg.ProtectedToken, true)
	if err != nil {
		return "", errors.New("当前 Windows 帐户无法读取已保存的令牌，请重新录入")
	}
	defer clear(plain)
	if !validToken(string(plain)) {
		return "", errNoToken
	}
	return string(plain), nil
}

func saveToken(token string) error {
	cfg, _ := readSettings()
	return saveSettings(token, cfg.Model, "")
}

func saveSettings(token, model, theme string) error {
	if _, err := resolveModel(model); err != nil {
		return err
	}
	if theme != "" && theme != normalizeTheme(theme) {
		return errors.New("请选择有效的外观主题")
	}
	cfg, err := readSettings()
	if err != nil && token == "" {
		return err
	}
	if model == defaultModel && cfg.Model == "" {
		model = ""
	}
	if theme == "" {
		theme = cfg.Theme
	}
	if err == nil && token == "" && model == cfg.Model && theme == cfg.Theme && len(cfg.ProtectedToken) == 0 {
		return nil
	}
	cfg.Model, cfg.Theme = model, theme
	if token != "" {
		if !validToken(token) {
			return errors.New("请输入百度 AI Studio 的有效访问令牌")
		}
		cfg.AccessToken = token
	} else if len(cfg.ProtectedToken) != 0 {
		cfg.AccessToken, err = tokenFromSettings(cfg)
		if err != nil {
			return err
		}
	}
	cfg.ProtectedToken = nil
	path, err := settingsPath()
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(path, data)
}

func normalizeTheme(theme string) string {
	switch theme {
	case "dark", "light":
		return theme
	default:
		return "system"
	}
}

func resolveModel(value string) (string, error) {
	if value == "" {
		return defaultModel, nil
	}
	if !modelShape.MatchString(value) {
		return "", errors.New("请填写百度官方 API 示例中的模型名")
	}
	return value, nil
}

func writeAtomic(path string, data []byte) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".paddleocr-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	_, err = temp.Write(data)
	closeErr := temp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(temp.Name(), path)
}
