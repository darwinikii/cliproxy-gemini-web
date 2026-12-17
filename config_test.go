package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParsePluginConfig(t *testing.T) {
	tests := []struct {
		name        string
		yaml        string
		wantErr     bool
		checkConfig func(*testing.T, pluginConfig)
	}{
		{
			name: "empty config uses defaults",
			yaml: "",
			checkConfig: func(t *testing.T, cfg pluginConfig) {
				if cfg.RefreshIntervalMinutes != 45 {
					t.Errorf("expected default refresh_interval_minutes=45, got %d", cfg.RefreshIntervalMinutes)
				}
				if cfg.MaxRetries != 3 {
					t.Errorf("expected default max_retries=3, got %d", cfg.MaxRetries)
				}
				if cfg.DefaultModel != "gemini-auto" {
					t.Errorf("expected default default_model=gemini-auto, got %s", cfg.DefaultModel)
				}
				if cfg.GeminiBL != "boq_gemini-web-uiserver_20261207.02_p0" {
					t.Errorf("expected default gemini_bl=boq_gemini-web-uiserver_20261207.02_p0, got %s", cfg.GeminiBL)
				}
				if cfg.ErrorReplies != nil {
					t.Errorf("expected default ErrorReplies=nil, got %v", cfg.ErrorReplies)
				}
				if cfg.MaxPromptBytes != 180000 {
					t.Errorf("expected default max_prompt_bytes=180000, got %d", cfg.MaxPromptBytes)
				}
				if cfg.MaxPromptAction != "stage" {
					t.Errorf("expected default max_prompt_action=stage, got %q", cfg.MaxPromptAction)
				}
				if cfg.StreamKeepaliveInterval != "15s" {
					t.Errorf("expected default stream_keepalive_interval=15s, got %q", cfg.StreamKeepaliveInterval)
				}
				if cfg.SessionIdleTTL != "6h" {
					t.Errorf("expected default session_idle_ttl=6h, got %q", cfg.SessionIdleTTL)
				}
				if cfg.SessionOneshotTTL != "30m" {
					t.Errorf("expected default session_oneshot_ttl=30m, got %q", cfg.SessionOneshotTTL)
				}
				if cfg.SessionCacheSize != 512 {
					t.Errorf("expected default session_cache_size=512, got %d", cfg.SessionCacheSize)
				}
				if cfg.AutoDeleteExpiredSessions != false {
					t.Errorf("expected default auto_delete_expired_sessions=false, got %v", cfg.AutoDeleteExpiredSessions)
				}
			},
		},
		{
			name: "full config",
			yaml: `
cookies: "test=cookie"
secure_1psid: "psid123"
secure_1psidts: "psidts456"
auth_user: "2"
allow_anonymous: true
temporary_chats: true
refresh_interval_minutes: 720
max_retries: 5
first_response_timeout: "120s"
stream_idle_timeout: "30s"
request_timeout: "3m"
proxy: "http://proxy:8080"
default_model: "gemini-3.5-flash"
reasoning_effort: "high"
gemini_bl: "custom-build-label"
cookie_cache_dir: "~/.cache/cookies"
max_prompt_bytes: 120000
max_prompt_action: "error"
stream_keepalive_interval: "20s"
session_idle_ttl: "8h"
session_oneshot_ttl: "45m"
session_cache_size: 256
auto_delete_expired_sessions: true
error_replies: |
  - "Custom error 1"
  - "Custom error 2"
`,
			checkConfig: func(t *testing.T, cfg pluginConfig) {
				if cfg.Cookies != "test=cookie" {
					t.Errorf("cookies mismatch: %s", cfg.Cookies)
				}
				if cfg.Secure1PSID != "psid123" {
					t.Errorf("secure_1psid mismatch: %s", cfg.Secure1PSID)
				}
				if cfg.Secure1PSIDTS != "psidts456" {
					t.Errorf("secure_1psidts mismatch: %s", cfg.Secure1PSIDTS)
				}
				if cfg.AuthUser != "2" {
					t.Errorf("auth_user mismatch: %s", cfg.AuthUser)
				}
				if !cfg.AllowAnonymous {
					t.Error("allow_anonymous should be true")
				}
				if !cfg.TemporaryChats {
					t.Error("temporary_chats should be true")
				}
				if cfg.RefreshIntervalMinutes != 720 {
					t.Errorf("refresh_interval_minutes mismatch: %d", cfg.RefreshIntervalMinutes)
				}
				if cfg.MaxRetries != 5 {
					t.Errorf("max_retries mismatch: %d", cfg.MaxRetries)
				}
				if cfg.FirstResponseTimeout != "120s" {
					t.Errorf("first_response_timeout mismatch: %s", cfg.FirstResponseTimeout)
				}
				if cfg.StreamIdleTimeout != "30s" {
					t.Errorf("stream_idle_timeout mismatch: %s", cfg.StreamIdleTimeout)
				}
				if cfg.RequestTimeout != "3m" {
					t.Errorf("request_timeout mismatch: %s", cfg.RequestTimeout)
				}
				if cfg.Proxy != "http://proxy:8080" {
					t.Errorf("proxy mismatch: %s", cfg.Proxy)
				}
				if cfg.DefaultModel != "gemini-3.5-flash" {
					t.Errorf("default_model mismatch: %s", cfg.DefaultModel)
				}
				if cfg.ReasoningEffort != "high" {
					t.Errorf("reasoning_effort mismatch: %s", cfg.ReasoningEffort)
				}
				if cfg.GeminiBL != "custom-build-label" {
					t.Errorf("gemini_bl mismatch: %s", cfg.GeminiBL)
				}
				home, _ := os.UserHomeDir()
				expected := filepath.Join(home, ".cache", "cookies")
				if cfg.CookieCacheDir != expected {
					t.Errorf("cookie_cache_dir not expanded: %s (expected %s)", cfg.CookieCacheDir, expected)
				}
				if len(cfg.ErrorReplies) != 2 {
					t.Errorf("expected 2 error replies, got %d", len(cfg.ErrorReplies))
				}
				if cfg.MaxPromptBytes != 120000 {
					t.Errorf("max_prompt_bytes mismatch: %d", cfg.MaxPromptBytes)
				}
				if cfg.MaxPromptAction != "error" {
					t.Errorf("max_prompt_action mismatch: %s", cfg.MaxPromptAction)
				}
				if cfg.StreamKeepaliveInterval != "20s" {
					t.Errorf("stream_keepalive_interval mismatch: %s", cfg.StreamKeepaliveInterval)
				}
				if cfg.SessionIdleTTL != "8h" {
					t.Errorf("session_idle_ttl mismatch: %s", cfg.SessionIdleTTL)
				}
				if cfg.SessionOneshotTTL != "45m" {
					t.Errorf("session_oneshot_ttl mismatch: %s", cfg.SessionOneshotTTL)
				}
				if cfg.SessionCacheSize != 256 {
					t.Errorf("session_cache_size mismatch: %d", cfg.SessionCacheSize)
				}
				if !cfg.AutoDeleteExpiredSessions {
					t.Error("auto_delete_expired_sessions should be true")
				}
			},
		},
		{
			name:    "invalid refresh_interval_minutes",
			yaml:    "refresh_interval_minutes: 5",
			wantErr: true,
		},
		{
			name:    "invalid max_retries",
			yaml:    "max_retries: -1",
			wantErr: true,
		},
		{
			name:    "invalid proxy URL",
			yaml:    "proxy: not-a-url",
			wantErr: true,
		},
		{
			name:    "invalid proxy scheme",
			yaml:    "proxy: ftp://proxy:8080",
			wantErr: true,
		},
		{
			name:    "invalid reasoning_effort",
			yaml:    "reasoning_effort: invalid",
			wantErr: true,
		},
		{
			name:    "invalid first_response_timeout",
			yaml:    "first_response_timeout: not-a-duration",
			wantErr: true,
		},
		{
			name:    "invalid max_prompt_bytes negative",
			yaml:    "max_prompt_bytes: -1",
			wantErr: true,
		},
		{
			name:    "invalid max_prompt_action",
			yaml:    "max_prompt_action: drop",
			wantErr: true,
		},
		{
			name: "max_prompt_action upload normalizes to stage",
			yaml: "max_prompt_action: upload",
			checkConfig: func(t *testing.T, cfg pluginConfig) {
				if cfg.MaxPromptAction != "stage" {
					t.Errorf("expected upload to normalize to stage, got %q", cfg.MaxPromptAction)
				}
			},
		},
		{
			name: "max_prompt_action trim",
			yaml: "max_prompt_action: trim",
			checkConfig: func(t *testing.T, cfg pluginConfig) {
				if cfg.MaxPromptAction != "trim" {
					t.Errorf("expected trim, got %q", cfg.MaxPromptAction)
				}
			},
		},
		{
			name: "max_prompt_action stage",
			yaml: "max_prompt_action: stage",
			checkConfig: func(t *testing.T, cfg pluginConfig) {
				if cfg.MaxPromptAction != "stage" {
					t.Errorf("expected stage, got %q", cfg.MaxPromptAction)
				}
			},
		},
		{
			name:    "invalid stream_keepalive_interval too small",
			yaml:    "stream_keepalive_interval: 2s",
			wantErr: true,
		},
		{
			name: "stream_keepalive_interval 0 disables",
			yaml: "stream_keepalive_interval: 0",
			checkConfig: func(t *testing.T, cfg pluginConfig) {
				if cfg.StreamKeepaliveInterval != "0s" {
					t.Errorf("expected 0s, got %q", cfg.StreamKeepaliveInterval)
				}
			},
		},
		{
			name:    "invalid session_idle_ttl",
			yaml:    "session_idle_ttl: 0s",
			wantErr: true,
		},
		{
			name:    "invalid session_oneshot_ttl",
			yaml:    "session_oneshot_ttl: -5m",
			wantErr: true,
		},
		{
			name:    "invalid session_cache_size too small",
			yaml:    "session_cache_size: 8",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := parsePluginConfig([]byte(tt.yaml))
			if tt.wantErr {
				if err == nil {
					t.Error("expected error but got none")
				}
				return
			}
			if err != nil {
				t.Errorf("unexpected error: %v", err)
				return
			}
			if tt.checkConfig != nil {
				tt.checkConfig(t, cfg)
			}
		})
	}
}

func TestResolveAuthDir(t *testing.T) {
	yaml := `
auth_dir: "~/.custom-auth"
`
	dir := resolveAuthDir([]byte(yaml))
	if dir == "" {
		t.Error("expected auth_dir to be resolved")
	}
	// Just check it's not empty and contains the path
	if !strings.Contains(dir, ".custom-auth") {
		t.Errorf("unexpected auth_dir: %s", dir)
	}
}

func TestNormalizeEffort(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"low", "low"},
		{"medium", "medium"},
		{"high", "high"},
		{"minimal", "low"},
		{"none", "low"},
		{"xhigh", "high"},
		{"max", "high"},
		{"", ""},
		{"invalid", ""},
	}
	for _, tt := range tests {
		result := normalizeEffort(tt.input)
		if result != tt.expected {
			t.Errorf("normalizeEffort(%q) = %q, want %q", tt.input, result, tt.expected)
		}
	}
}

func TestCookieFingerprint(t *testing.T) {
	fp := cookieFingerprint("__Secure-1PSID=abc123; __Secure-1PSIDTS=def456")
	if fp == "none" || fp == "" {
		t.Error("expected fingerprint for non-empty cookie")
	}
	if fp == "none" {
		t.Error("fingerprint should not be 'none' for non-empty cookie")
	}

	emptyFP := cookieFingerprint("")
	if emptyFP != "none" {
		t.Errorf("expected 'none' for empty cookie, got %s", emptyFP)
	}
}

func TestConfigFieldsInRegistration(t *testing.T) {
	reg := pluginRegistration()
	fields := make(map[string]configField)
	for _, f := range reg.Metadata.ConfigFields {
		fields[f.Name] = f
	}

	expectedFields := []string{
		"cookies", "secure_1psid", "secure_1psidts", "auth_user",
		"allow_anonymous", "temporary_chats", "refresh_interval_minutes",
		"max_retries", "first_response_timeout", "stream_idle_timeout",
		"request_timeout", "proxy", "default_model", "reasoning_effort",
		"gemini_bl", "cookie_cache_dir", "error_replies",
		"max_prompt_bytes", "max_prompt_action", "stream_keepalive_interval",
		"session_idle_ttl", "session_oneshot_ttl", "session_cache_size",
		"auto_delete_expired_sessions",
	}

	for _, name := range expectedFields {
		if _, ok := fields[name]; !ok {
			t.Errorf("missing config field: %s", name)
		}
	}

	if fields["reasoning_effort"].Type != "enum" {
		t.Errorf("reasoning_effort should be enum type")
	}
	expectedEnums := []string{"low", "medium", "high"}
	if len(fields["reasoning_effort"].EnumValues) != len(expectedEnums) {
		t.Errorf("reasoning_effort enum values mismatch: %v", fields["reasoning_effort"].EnumValues)
	}
}

func TestCapabilities(t *testing.T) {
	reg := pluginRegistration()
	caps := reg.Capabilities

	if !caps.ModelRegistrar {
		t.Error("ModelRegistrar should be true")
	}
	if !caps.ModelProvider {
		t.Error("ModelProvider should be true")
	}
	if !caps.ModelRouter {
		t.Error("ModelRouter should be true")
	}
	if !caps.Executor {
		t.Error("Executor should be true")
	}
	if caps.ExecutorModelScope != "oauth" {
		t.Errorf("ExecutorModelScope should be 'oauth', got %s", caps.ExecutorModelScope)
	}
	if !caps.ManagementAPI {
		t.Error("ManagementAPI should be true")
	}
	if !caps.QuotaProvider {
		t.Error("QuotaProvider should be true")
	}
	if !caps.AuthProvider {
		t.Error("AuthProvider should be true")
	}
	if caps.Scheduler {
		t.Error("Scheduler should be false")
	}
}
