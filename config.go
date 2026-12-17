package main

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	pluginID      = "cliproxy-gemini-web"
	providerID    = "gemini-web"
	schemaVersion = 6
)

var pluginVersion = "0.1.0"

type pluginConfig struct {
	Cookies                   string
	Secure1PSID               string
	Secure1PSIDTS             string
	AuthUser                  string
	AllowAnonymous            bool
	TemporaryChats            bool
	SaveHistory               bool
	RefreshIntervalMinutes    int
	MaxRetries                int
	FirstResponseTimeout      string
	StreamIdleTimeout         string
	RequestTimeout            string
	Proxy                     string
	DefaultModel              string
	ReasoningEffort           string
	GeminiBL                  string
	CookieCacheDir            string
	ErrorReplies              []string
	MaxPromptBytes            int
	MaxPromptAction           string
	StreamKeepaliveInterval   string
	SessionIdleTTL            string
	SessionOneshotTTL         string
	SessionCacheSize          int
	AutoDeleteExpiredSessions bool `yaml:"auto_delete_expired_sessions"`
	// Internal: populated from host config
	AuthDir string
}

func defaultConfig() pluginConfig {
	return pluginConfig{
		RefreshIntervalMinutes:    45,
		MaxRetries:                3,
		FirstResponseTimeout:      "180s",
		StreamIdleTimeout:         "60s",
		RequestTimeout:            "5m",
		DefaultModel:              "gemini-auto",
		GeminiBL:                  "boq_gemini-web-uiserver_20261207.02_p0",
		ReasoningEffort:           "",
		AllowAnonymous:            false,
		TemporaryChats:            false,
		SaveHistory:               true,
		ErrorReplies:              nil,
		MaxPromptBytes:            180000,
		MaxPromptAction:           "stage",
		StreamKeepaliveInterval:   "15s",
		SessionIdleTTL:            "6h",
		SessionOneshotTTL:         "30m",
		SessionCacheSize:          512,
		AutoDeleteExpiredSessions: false,
	}
}

var configState = struct {
	sync.RWMutex
	value pluginConfig
}{value: defaultConfig()}

func setConfig(cfg pluginConfig) {
	configState.Lock()
	configState.value = cfg
	configState.Unlock()
	invalidateModels()
	enforceSessionCacheLimit(cfg)
}

func currentConfig() pluginConfig {
	configState.RLock()
	defer configState.RUnlock()
	return configState.value
}

func parsePluginConfig(raw []byte) (pluginConfig, error) {
	cfg := defaultConfig()
	if len(raw) == 0 {
		return cfg, nil
	}

	lines := strings.Split(string(raw), "\n")
	for lineNo, line := range lines {
		line = strings.TrimSpace(stripYAMLComment(line))
		if line == "" || strings.HasPrefix(line, "---") {
			continue
		}
		idx := strings.IndexByte(line, ':')
		if idx < 0 {
			continue
		}
		key := normalizeConfigKey(strings.TrimSpace(line[:idx]))
		value := strings.TrimSpace(line[idx+1:])
		if value == "" {
			continue
		}
		value = unquoteYAMLScalar(value)
		if value == "" || value == "~" || value == "null" {
			continue
		}

		switch key {
		case "cookies":
			cfg.Cookies = value
		case "secure_1psid":
			cfg.Secure1PSID = value
		case "secure_1psidts":
			cfg.Secure1PSIDTS = value
		case "auth_user":
			cfg.AuthUser = value
		case "allow_anonymous":
			parsed, err := strconv.ParseBool(value)
			if err != nil {
				return pluginConfig{}, fmt.Errorf("line %d: allow_anonymous must be true or false", lineNo+1)
			}
			cfg.AllowAnonymous = parsed
		case "temporary_chats":
			parsed, err := strconv.ParseBool(value)
			if err != nil {
				return pluginConfig{}, fmt.Errorf("line %d: temporary_chats must be true or false", lineNo+1)
			}
			cfg.TemporaryChats = parsed
		case "save_history":
			parsed, err := strconv.ParseBool(value)
			if err != nil {
				return pluginConfig{}, fmt.Errorf("line %d: save_history must be true or false", lineNo+1)
			}
			cfg.SaveHistory = parsed
		case "refresh_interval_minutes":
			parsed, err := strconv.Atoi(value)
			if err != nil || parsed < 10 {
				return pluginConfig{}, fmt.Errorf("line %d: invalid refresh_interval_minutes %q: must be an integer >= 10", lineNo+1, value)
			}
			cfg.RefreshIntervalMinutes = parsed
		case "max_retries":
			parsed, err := strconv.Atoi(value)
			if err != nil || parsed < 0 {
				return pluginConfig{}, fmt.Errorf("line %d: invalid max_retries %q: must be an integer >= 0", lineNo+1, value)
			}
			cfg.MaxRetries = parsed
		case "first_response_timeout":
			if _, err := time.ParseDuration(value); err != nil {
				return pluginConfig{}, fmt.Errorf("line %d: invalid first_response_timeout %q: %w", lineNo+1, value, err)
			}
			cfg.FirstResponseTimeout = value
		case "stream_idle_timeout":
			if _, err := time.ParseDuration(value); err != nil {
				return pluginConfig{}, fmt.Errorf("line %d: invalid stream_idle_timeout %q: %w", lineNo+1, value, err)
			}
			cfg.StreamIdleTimeout = value
		case "request_timeout":
			if _, err := time.ParseDuration(value); err != nil {
				return pluginConfig{}, fmt.Errorf("line %d: invalid request_timeout %q: %w", lineNo+1, value, err)
			}
			cfg.RequestTimeout = value
		case "proxy":
			if _, err := url.Parse(value); err != nil {
				return pluginConfig{}, fmt.Errorf("line %d: invalid proxy URL %q: %w", lineNo+1, value, err)
			}
			// Validate scheme
			proxyURL, _ := url.Parse(value)
			if proxyURL != nil {
				scheme := strings.ToLower(proxyURL.Scheme)
				if scheme != "http" && scheme != "https" && scheme != "socks5" && scheme != "socks5h" {
					return pluginConfig{}, fmt.Errorf("line %d: invalid proxy scheme %q: must be http, https, socks5, or socks5h", lineNo+1, scheme)
				}
				if proxyURL.Host == "" {
					return pluginConfig{}, fmt.Errorf("line %d: proxy URL must have a host", lineNo+1)
				}
			}
			cfg.Proxy = value
		case "default_model":
			cfg.DefaultModel = value
		case "reasoning_effort":
			effort := normalizeEffort(value)
			if effort == "" && value != "" {
				return pluginConfig{}, fmt.Errorf("line %d: invalid reasoning_effort %q: must be low, medium, high, or empty", lineNo+1, value)
			}
			cfg.ReasoningEffort = effort
		case "gemini_bl":
			cfg.GeminiBL = value
		case "cookie_cache_dir":
			cfg.CookieCacheDir = expandHome(value)
		case "max_prompt_bytes":
			parsed, err := strconv.Atoi(value)
			if err != nil || parsed < 0 {
				return pluginConfig{}, fmt.Errorf("line %d: invalid max_prompt_bytes %q: must be an integer >= 0", lineNo+1, value)
			}
			cfg.MaxPromptBytes = parsed
		case "max_prompt_action":
			act := strings.ToLower(strings.TrimSpace(value))
			if act == "upload" {
				act = "stage"
			}
			if act != "stage" && act != "trim" && act != "error" {
				return pluginConfig{}, fmt.Errorf("line %d: invalid max_prompt_action %q: must be \"stage\", \"trim\", or \"error\"", lineNo+1, value)
			}
			cfg.MaxPromptAction = act
		case "stream_keepalive_interval":
			v := strings.TrimSpace(value)
			if v == "0" {
				v = "0s"
			}
			d, err := time.ParseDuration(v)
			if err != nil || d < 0 || (d > 0 && d < 5*time.Second) {
				return pluginConfig{}, fmt.Errorf("line %d: invalid stream_keepalive_interval %q: must be 0s or a duration >= 5s", lineNo+1, value)
			}
			cfg.StreamKeepaliveInterval = v
		case "session_idle_ttl":
			d, err := time.ParseDuration(value)
			if err != nil || d <= 0 {
				return pluginConfig{}, fmt.Errorf("line %d: invalid session_idle_ttl %q: must be a positive duration", lineNo+1, value)
			}
			cfg.SessionIdleTTL = value
		case "session_oneshot_ttl":
			d, err := time.ParseDuration(value)
			if err != nil || d <= 0 {
				return pluginConfig{}, fmt.Errorf("line %d: invalid session_oneshot_ttl %q: must be a positive duration", lineNo+1, value)
			}
			cfg.SessionOneshotTTL = value
		case "session_cache_size":
			parsed, err := strconv.Atoi(value)
			if err != nil || parsed < 16 {
				return pluginConfig{}, fmt.Errorf("line %d: invalid session_cache_size %q: must be an integer >= 16", lineNo+1, value)
			}
			cfg.SessionCacheSize = parsed
		case "auto_delete_expired_sessions":
			parsed, err := strconv.ParseBool(value)
			if err != nil {
				return pluginConfig{}, fmt.Errorf("line %d: auto_delete_expired_sessions must be true or false", lineNo+1)
			}
			cfg.AutoDeleteExpiredSessions = parsed
		case "error_replies":
			// Handle YAML literal block (|) and regular lines
			if value == "|" || value == "" {
				// Collect subsequent indented lines
				for j := lineNo + 1; j < len(lines); j++ {
					nextLine := lines[j]
					trimmed := strings.TrimSpace(nextLine)
					if trimmed == "" || strings.HasPrefix(trimmed, "#") {
						continue
					}
					// Check if this line is a new key (contains ':' at non-indented position)
					if !strings.HasPrefix(nextLine, "  ") && !strings.HasPrefix(nextLine, "\t") {
						// Not indented, stop collecting
						break
					}
					line := strings.TrimSpace(trimmed)
					line = strings.TrimPrefix(line, "- ")
					line = strings.Trim(line, "\"'")
					if line != "" {
						cfg.ErrorReplies = append(cfg.ErrorReplies, line)
					}
				}
			} else {
				// Single-line value, split by newlines
				for _, reply := range strings.Split(value, "\n") {
					reply = strings.TrimSpace(reply)
					reply = strings.TrimPrefix(reply, "- ")
					reply = strings.Trim(reply, "\"'")
					if reply != "" {
						cfg.ErrorReplies = append(cfg.ErrorReplies, reply)
					}
				}
			}
		}
	}

	// Validate timeouts
	for _, field := range []struct {
		name  string
		value string
	}{
		{"first_response_timeout", cfg.FirstResponseTimeout},
		{"stream_idle_timeout", cfg.StreamIdleTimeout},
		{"request_timeout", cfg.RequestTimeout},
	} {
		if field.value != "" {
			if _, err := time.ParseDuration(field.value); err != nil {
				return pluginConfig{}, fmt.Errorf("invalid %s %q: %w", field.name, field.value, err)
			}
		}
	}

	return cfg, nil
}

func normalizeConfigKey(s string) string {
	s = strings.TrimSpace(strings.ToLower(s))
	s = strings.ReplaceAll(s, "-", "_")
	return s
}

func stripYAMLComment(line string) string {
	var quote rune
	escaped := false
	for i, r := range line {
		if escaped {
			escaped = false
			continue
		}
		if quote == '"' && r == '\\' {
			escaped = true
			continue
		}
		if r == '\'' || r == '"' {
			if quote == 0 {
				quote = r
			} else if quote == r {
				quote = 0
			}
			continue
		}
		if r == '#' && quote == 0 {
			return line[:i]
		}
	}
	return line
}

func unquoteYAMLScalar(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 2 {
		if v[0] == '\'' && v[len(v)-1] == '\'' {
			return strings.ReplaceAll(v[1:len(v)-1], "''", "'")
		}
		if v[0] == '"' && v[len(v)-1] == '"' {
			if unquoted, err := strconv.Unquote(v); err == nil {
				return unquoted
			}
		}
	}
	return v
}

func expandHome(path string) string {
	trimmed := strings.TrimSpace(path)
	if strings.HasPrefix(trimmed, "~/") || strings.HasPrefix(trimmed, `~\`) || trimmed == "~" {
		home, err := os.UserHomeDir()
		if err == nil && home != "" {
			if trimmed == "~" {
				return home
			}
			return filepath.Join(home, trimmed[2:])
		}
	}
	return trimmed
}

func normalizeEffort(s string) string {
	s = strings.TrimSpace(strings.ToLower(s))
	switch s {
	case "low", "minimal", "none":
		return "low"
	case "medium", "med":
		return "medium"
	case "high", "xhigh", "max":
		return "high"
	case "":
		return ""
	default:
		return ""
	}
}

func resolveAuthDir(configYAML []byte) string {
	for _, line := range strings.Split(string(configYAML), "\n") {
		line = strings.TrimSpace(stripYAMLComment(line))
		if line == "" {
			continue
		}
		idx := strings.IndexByte(line, ':')
		if idx < 0 {
			continue
		}
		key := normalizeConfigKey(strings.TrimSpace(line[:idx]))
		if key == "auth_dir" {
			val := unquoteYAMLScalar(strings.TrimSpace(line[idx+1:]))
			if val != "" {
				return expandHome(val)
			}
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".cli-proxy-api")
	}
	return ""
}

var authDirState struct {
	sync.RWMutex
	dir string
}

func setAuthDir(dir string) {
	authDirState.Lock()
	authDirState.dir = dir
	authDirState.Unlock()
}

func rememberAuthDir(dir string) {
	if dir = strings.TrimSpace(dir); dir != "" {
		setAuthDir(dir)
	}
}

func currentAuthDir() string {
	authDirState.RLock()
	defer authDirState.RUnlock()
	return authDirState.dir
}

func cookieFingerprint(cookieHeader string) string {
	if cookieHeader == "" {
		return "none"
	}
	sum := sha256.Sum256([]byte(cookieHeader))
	return fmt.Sprintf("sha256:%x", sum[:8])
}

func makeHTTPClient(cfg pluginConfig, jar http.CookieJar) *http.Client {
	var proxyURL *url.URL
	if cfg.Proxy != "" {
		if parsed, err := url.Parse(cfg.Proxy); err == nil {
			proxyURL = parsed
		}
	}
	timeout, _ := time.ParseDuration(cfg.RequestTimeout)
	if timeout == 0 {
		timeout = 5 * time.Minute
	}
	return &http.Client{
		Transport: newChromeRoundTripper(proxyURL),
		Jar:       jar,
		Timeout:   timeout,
	}
}
