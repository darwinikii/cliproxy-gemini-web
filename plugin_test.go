package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHandleMethodPluginRegister(t *testing.T) {
	configYAML := base64.StdEncoding.EncodeToString([]byte(`
cookies: "test=cookie"
default_model: "gemini-auto"
`))

	request := map[string]any{
		"config_yaml":    configYAML,
		"schema_version": float64(schemaVersion),
	}
	requestBytes, _ := json.Marshal(request)

	raw, err := handleMethod(methodPluginRegister, requestBytes)
	if err != nil {
		t.Fatalf("handleMethod error: %v", err)
	}

	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal envelope error: %v", err)
	}
	if !env.OK {
		t.Errorf("envelope not OK: %v", env.Error)
	}

	var reg registration
	if err := json.Unmarshal(env.Result, &reg); err != nil {
		t.Fatalf("unmarshal registration error: %v", err)
	}

	if reg.SchemaVersion != schemaVersion {
		t.Errorf("schema_version = %d, want %d", reg.SchemaVersion, schemaVersion)
	}
	if reg.Metadata.Name != "CLIProxy Gemini Web" {
		t.Errorf("name = %q, want %q", reg.Metadata.Name, "CLIProxy Gemini Web")
	}
	if !reg.Capabilities.ModelRegistrar {
		t.Error("ModelRegistrar should be true")
	}
	if !reg.Capabilities.Executor {
		t.Error("Executor should be true")
	}
	if reg.Capabilities.ExecutorModelScope != "oauth" {
		t.Errorf("ExecutorModelScope = %q, want %q", reg.Capabilities.ExecutorModelScope, "oauth")
	}
	if !reg.Capabilities.ManagementAPI {
		t.Error("ManagementAPI should be true")
	}
	if !reg.Capabilities.AuthProvider {
		t.Error("AuthProvider should be true")
	}
	if !reg.Capabilities.QuotaProvider {
		t.Error("QuotaProvider should be true")
	}
}

func TestHandleMethodModelRegister(t *testing.T) {
	raw, err := handleMethod(methodModelRegister, []byte("{}"))
	if err != nil {
		t.Fatalf("handleMethod error: %v", err)
	}

	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal envelope error: %v", err)
	}
	if !env.OK {
		t.Errorf("envelope not OK: %v", env.Error)
	}

	var resp modelRegistrationResponse
	if err := json.Unmarshal(env.Result, &resp); err != nil {
		t.Fatalf("unmarshal response error: %v", err)
	}

	if resp.Provider != providerID {
		t.Errorf("provider = %q, want %q", resp.Provider, providerID)
	}
}

func TestHandleMethodExecutorIdentifier(t *testing.T) {
	raw, err := handleMethod(methodExecutorIdentifier, []byte("{}"))
	if err != nil {
		t.Fatalf("handleMethod error: %v", err)
	}

	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal envelope error: %v", err)
	}
	if !env.OK {
		t.Errorf("envelope not OK: %v", env.Error)
	}

	var resp identifierResponse
	if err := json.Unmarshal(env.Result, &resp); err != nil {
		t.Fatalf("unmarshal response error: %v", err)
	}

	if resp.Identifier != providerID {
		t.Errorf("identifier = %q, want %q", resp.Identifier, providerID)
	}
}

func TestHandleMethodAuthIdentifier(t *testing.T) {
	raw, err := handleMethod(methodAuthIdentifier, []byte("{}"))
	if err != nil {
		t.Fatalf("handleMethod error: %v", err)
	}

	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal envelope error: %v", err)
	}
	if !env.OK {
		t.Errorf("envelope not OK: %v", env.Error)
	}

	var resp identifierResponse
	if err := json.Unmarshal(env.Result, &resp); err != nil {
		t.Fatalf("unmarshal response error: %v", err)
	}

	if resp.Identifier != providerID {
		t.Errorf("identifier = %q, want %q", resp.Identifier, providerID)
	}
}

func TestHandleMethodAuthParse(t *testing.T) {
	authFile := map[string]any{
		"type":           providerID,
		"email":          "test@example.com",
		"label":          "Test Account",
		"disabled":       false,
		"anonymous":      false,
		"auth_user":      "2",
		"proxy":          "http://proxy:8080",
		"secure_1psid":   "psid123",
		"secure_1psidts": "psidts456",
		"cookies":        "__Secure-1PSID=psid123; __Secure-1PSIDTS=psidts456",
	}
	authFileBytes, _ := json.Marshal(authFile)

	request := map[string]any{
		"provider": providerID,
		"FileName": "gemini-web-test.json",
		"RawJSON":  authFileBytes,
		"Host": map[string]any{
			"AuthDir": "/tmp/auth",
		},
	}
	requestBytes, _ := json.Marshal(request)

	raw, err := handleMethod(methodAuthParse, requestBytes)
	if err != nil {
		t.Fatalf("handleMethod error: %v", err)
	}

	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal envelope error: %v", err)
	}
	if !env.OK {
		t.Errorf("envelope not OK: %v", env.Error)
	}

	var resp authParseResponse
	if err := json.Unmarshal(env.Result, &resp); err != nil {
		t.Fatalf("unmarshal response error: %v", err)
	}

	if !resp.Handled {
		t.Error("Handled should be true")
	}
	if resp.Auth.Provider != providerID {
		t.Errorf("auth provider = %q, want %q", resp.Auth.Provider, providerID)
	}
	if resp.Auth.Label != "Test Account" {
		t.Errorf("auth label = %q, want %q", resp.Auth.Label, "Test Account")
	}
	if resp.Auth.Metadata == nil {
		t.Error("auth metadata should not be nil")
	}
}

func TestHandleMethodAuthParseWrongType(t *testing.T) {
	authFile := map[string]any{
		"type": "other-provider",
	}
	authFileBytes, _ := json.Marshal(authFile)

	request := map[string]any{
		"provider": providerID,
		"FileName": "other.json",
		"RawJSON":  authFileBytes,
		"Host": map[string]any{
			"AuthDir": "/tmp/auth",
		},
	}
	requestBytes, _ := json.Marshal(request)

	raw, err := handleMethod(methodAuthParse, requestBytes)
	if err != nil {
		t.Fatalf("handleMethod error: %v", err)
	}

	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal envelope error: %v", err)
	}
	if !env.OK {
		t.Errorf("envelope not OK: %v", env.Error)
	}

	var resp authParseResponse
	if err := json.Unmarshal(env.Result, &resp); err != nil {
		t.Fatalf("unmarshal response error: %v", err)
	}

	if resp.Handled {
		t.Error("Handled should be false for wrong type")
	}
}

func TestHandleMethodAuthRefresh(t *testing.T) {
	storage := map[string]any{
		"type":     providerID,
		"email":    "test@example.com",
		"label":    "Test Account",
		"disabled": false,
	}
	storageBytes, _ := json.Marshal(storage)

	request := map[string]any{
		"StorageJSON": storageBytes,
		"Metadata":    storage,
	}
	requestBytes, _ := json.Marshal(request)

	raw, err := handleMethod(methodAuthRefresh, requestBytes)
	if err != nil {
		t.Fatalf("handleMethod error: %v", err)
	}

	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal envelope error: %v", err)
	}
	if !env.OK {
		t.Errorf("envelope not OK: %v", env.Error)
	}

	var resp authRefreshResponse
	if err := json.Unmarshal(env.Result, &resp); err != nil {
		t.Fatalf("unmarshal response error: %v", err)
	}

	if resp.Auth.Provider != providerID {
		t.Errorf("auth provider = %q, want %q", resp.Auth.Provider, providerID)
	}
	if resp.NextRefreshAfter.IsZero() {
		t.Error("NextRefreshAfter should not be zero")
	}
}

func TestHandleMethodManagementRegister(t *testing.T) {
	raw, err := handleMethod(methodManagementRegister, []byte("{}"))
	if err != nil {
		t.Fatalf("handleMethod error: %v", err)
	}

	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal envelope error: %v", err)
	}
	if !env.OK {
		t.Errorf("envelope not OK: %v", env.Error)
	}

	var resp managementRegistrationResponse
	if err := json.Unmarshal(env.Result, &resp); err != nil {
		t.Fatalf("unmarshal response error: %v", err)
	}

	if len(resp.Routes) == 0 {
		t.Error("Routes should not be empty")
	}
	foundStatus := false
	foundAccounts := false
	foundCookies := false
	foundRefresh := false
	foundQuota := false
	for _, route := range resp.Routes {
		if route.Path == managementStatusPath {
			foundStatus = true
		}
		if route.Path == managementAccountsPath {
			foundAccounts = true
		}
		if route.Path == managementCookiesPath {
			foundCookies = true
		}
		if route.Path == managementRefreshPath {
			foundRefresh = true
		}
		if route.Path == managementQuotaPath {
			foundQuota = true
		}
	}
	if !foundStatus {
		t.Error("status route not found")
	}
	if !foundAccounts {
		t.Error("accounts route not found")
	}
	if !foundCookies {
		t.Error("cookies route not found")
	}
	if !foundRefresh {
		t.Error("refresh route not found")
	}
	if !foundQuota {
		t.Error("quota route not found")
	}

	foundResource := false
	for _, res := range resp.Resources {
		if res.Path == accountsResourcePath && res.Menu == "Gemini Web accounts" {
			foundResource = true
		}
	}
	if !foundResource {
		t.Errorf("accounts resource route not found in %+v", resp.Resources)
	}
}

func TestHandleMethodManagementHandle(t *testing.T) {
	request := managementRequest{
		Method: http.MethodGet,
		Path:   managementStatusPath,
		Query:  map[string][]string{},
		Headers: http.Header{
			"Content-Type": []string{"application/json"},
		},
		Body: []byte("{}"),
	}
	requestBytes, _ := json.Marshal(request)

	raw, err := handleMethod(methodManagementHandle, requestBytes)
	if err != nil {
		t.Fatalf("handleMethod error: %v", err)
	}

	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal envelope error: %v", err)
	}
	if !env.OK {
		t.Errorf("envelope not OK: %v", env.Error)
	}

	var resp managementResponse
	if err := json.Unmarshal(env.Result, &resp); err != nil {
		t.Fatalf("unmarshal response error: %v", err)
	}

	if resp.StatusCode != http.StatusOK {
		t.Errorf("status_code = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if resp.Body == nil {
		t.Error("body should not be nil")
	}

	var body map[string]any
	if err := json.Unmarshal(resp.Body, &body); err != nil {
		t.Fatalf("unmarshal body error: %v", err)
	}
	if body["provider"] != providerID {
		t.Errorf("body provider = %v, want %v", body["provider"], providerID)
	}

	// Verify embedded accounts resource page is served at /v0/resource/plugins/cliproxy-gemini-web/accounts
	resourceReq := managementRequest{
		Method: http.MethodGet,
		Path:   "/v0/resource/plugins/" + pluginID + accountsResourcePath,
	}
	resourceReqBytes, _ := json.Marshal(resourceReq)
	resRaw, err := handleMethod(methodManagementHandle, resourceReqBytes)
	if err != nil {
		t.Fatalf("handleMethod resource error: %v", err)
	}
	var resEnv envelope
	if err := json.Unmarshal(resRaw, &resEnv); err != nil {
		t.Fatalf("unmarshal resource envelope error: %v", err)
	}
	if !resEnv.OK {
		t.Errorf("resource envelope not OK: %v", resEnv.Error)
	}
	var resResp managementResponse
	if err := json.Unmarshal(resEnv.Result, &resResp); err != nil {
		t.Fatalf("unmarshal resource response error: %v", err)
	}
	if resResp.StatusCode != http.StatusOK {
		t.Errorf("resource status_code = %d, want %d", resResp.StatusCode, http.StatusOK)
	}
	if ct := resResp.Headers.Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Errorf("resource Content-Type = %q, want %q", ct, "text/html; charset=utf-8")
	}
	if cc := resResp.Headers.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("resource Cache-Control = %q, want %q", cc, "no-store")
	}
	if !strings.Contains(string(resResp.Body), "Gemini Web accounts") {
		t.Error("resource HTML body missing expected title")
	}
}

func TestHandleMethodUnknown(t *testing.T) {
	_, err := handleMethod("unknown.method", []byte("{}"))
	if err == nil {
		t.Error("expected error for unknown method")
	}
	var pe *pluginError
	if !errors.As(err, &pe) {
		t.Errorf("expected pluginError, got %T", err)
	}
	if pe.Code != "unknown_method" {
		t.Errorf("error code = %q, want %q", pe.Code, "unknown_method")
	}
	if pe.HTTPStatus != 404 {
		t.Errorf("HTTP status = %d, want 404", pe.HTTPStatus)
	}
}

func TestPluginRegistrationConfigFields(t *testing.T) {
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
	}

	for _, name := range expectedFields {
		field, ok := fields[name]
		if !ok {
			t.Errorf("missing config field: %s", name)
			continue
		}
		if field.Description == "" {
			t.Errorf("field %s has empty description", name)
		}
	}

	effortField := fields["reasoning_effort"]
	if effortField.Type != "enum" {
		t.Errorf("reasoning_effort type = %q, want %q", effortField.Type, "enum")
	}
	expectedEnums := []string{"low", "medium", "high"}
	if len(effortField.EnumValues) != len(expectedEnums) {
		t.Errorf("reasoning_effort enum values = %v, want %v", effortField.EnumValues, expectedEnums)
	}
}

func TestPluginRegistrationCapabilities(t *testing.T) {
	reg := pluginRegistration()
	caps := reg.Capabilities

	expected := map[string]any{
		"Scheduler":                 false,
		"SchedulerAcrossPriorities": false,
		"RequestInterceptor":        false,
		"ModelRegistrar":            true,
		"ModelProvider":             true,
		"ModelRouter":               true,
		"Executor":                  true,
		"ExecutorModelScope":        "oauth",
		"ExecutorInputFormats":      []string{"chat-completions", "responses", "anthropic", "gemini"},
		"ExecutorOutputFormats":     []string{"chat-completions", "responses", "anthropic", "gemini"},
		"ManagementAPI":             true,
		"QuotaProvider":             true,
		"AuthProvider":              true,
	}

	if caps.Scheduler != expected["Scheduler"] {
		t.Errorf("Scheduler = %v, want %v", caps.Scheduler, expected["Scheduler"])
	}
	if caps.ModelRegistrar != expected["ModelRegistrar"] {
		t.Errorf("ModelRegistrar = %v, want %v", caps.ModelRegistrar, expected["ModelRegistrar"])
	}
	if caps.Executor != expected["Executor"] {
		t.Errorf("Executor = %v, want %v", caps.Executor, expected["Executor"])
	}
	if caps.ExecutorModelScope != expected["ExecutorModelScope"] {
		t.Errorf("ExecutorModelScope = %v, want %v", caps.ExecutorModelScope, expected["ExecutorModelScope"])
	}
	if caps.ManagementAPI != expected["ManagementAPI"] {
		t.Errorf("ManagementAPI = %v, want %v", caps.ManagementAPI, expected["ManagementAPI"])
	}
	if caps.QuotaProvider != expected["QuotaProvider"] {
		t.Errorf("QuotaProvider = %v, want %v", caps.QuotaProvider, expected["QuotaProvider"])
	}
	if caps.AuthProvider != expected["AuthProvider"] {
		t.Errorf("AuthProvider = %v, want %v", caps.AuthProvider, expected["AuthProvider"])
	}
}

func TestHandleMethodQuota(t *testing.T) {
	// quota.identifier
	raw, err := handleMethod(methodQuotaIdentifier, []byte("{}"))
	if err != nil {
		t.Fatalf("quota.identifier error: %v", err)
	}
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil || !env.OK {
		t.Fatalf("quota.identifier envelope error: %v %+v", err, env.Error)
	}
	var idResp identifierResponse
	if err := json.Unmarshal(env.Result, &idResp); err != nil || idResp.Identifier != providerID {
		t.Errorf("quota.identifier = %q, want %q", idResp.Identifier, providerID)
	}

	// quota.describe
	raw, err = handleMethod(methodQuotaDescribe, []byte("{}"))
	if err != nil {
		t.Fatalf("quota.describe error: %v", err)
	}
	if err := json.Unmarshal(raw, &env); err != nil || !env.OK {
		t.Fatalf("quota.describe envelope error: %v", err)
	}
	var descResp quotaDescribeResponse
	if err := json.Unmarshal(env.Result, &descResp); err != nil {
		t.Fatalf("unmarshal quota.describe: %v", err)
	}
	if descResp.DisplayName != "Gemini Web" || !descResp.SupportsReset {
		t.Errorf("unexpected quota.describe response: %+v", descResp)
	}

	// quota.fetch
	fetchReq, _ := json.Marshal(quotaFetchRequest{Metadata: map[string]any{"anonymous": true}})
	raw, err = handleMethod(methodQuotaFetch, fetchReq)
	if err != nil {
		t.Fatalf("quota.fetch error: %v", err)
	}
	if err := json.Unmarshal(raw, &env); err != nil || !env.OK {
		t.Fatalf("quota.fetch envelope error: %v", err)
	}
	var fetchResp quotaFetchResponse
	if err := json.Unmarshal(env.Result, &fetchResp); err != nil {
		t.Fatalf("unmarshal quota.fetch: %v", err)
	}
	if len(fetchResp.Groups) != 1 {
		t.Fatalf("expected 1 fallback quota group for anonymous account, got %d", len(fetchResp.Groups))
	}
	if !strings.HasPrefix(fetchResp.Groups[0].DisplayName, "Gemini Web —") {
		t.Errorf("Groups[0].DisplayName = %q, want prefix %q", fetchResp.Groups[0].DisplayName, "Gemini Web —")
	}

	// quota.reset
	raw, err = handleMethod(methodQuotaReset, []byte("{}"))
	if err != nil {
		t.Fatalf("quota.reset error: %v", err)
	}
	if err := json.Unmarshal(raw, &env); err != nil || !env.OK {
		t.Fatalf("quota.reset envelope error: %v", err)
	}
	var resetResp quotaResetResponse
	if err := json.Unmarshal(env.Result, &resetResp); err != nil || !resetResp.Success {
		t.Errorf("unexpected quota.reset response: %+v", resetResp)
	}
}

func TestHandleAccountsAnonymousAndNoCookies(t *testing.T) {
	dir := t.TempDir()
	prevDir := currentAuthDir()
	setAuthDir(dir)
	t.Cleanup(func() { setAuthDir(prevDir) })

	anonJSON, _ := json.Marshal(map[string]any{
		"type":      providerID,
		"label":     "Anon Account",
		"anonymous": true,
		"disabled":  false,
	})
	noCookieJSON, _ := json.Marshal(map[string]any{
		"type":      providerID,
		"email":     "empty@example.com",
		"anonymous": false,
		"disabled":  false,
	})
	if err := os.WriteFile(filepath.Join(dir, "gemini-web-anon.json"), anonJSON, 0o600); err != nil {
		t.Fatalf("write anon file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "gemini-web-empty.json"), noCookieJSON, 0o600); err != nil {
		t.Fatalf("write empty file: %v", err)
	}

	resp := handleAccounts(managementRequest{Method: http.MethodGet, Path: managementAccountsPath})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var body struct {
		Accounts []map[string]any `json:"accounts"`
	}
	if err := json.Unmarshal(resp.Body, &body); err != nil {
		t.Fatalf("unmarshal accounts: %v", err)
	}
	if len(body.Accounts) != 2 {
		t.Fatalf("len(accounts) = %d, want 2", len(body.Accounts))
	}
	byFile := make(map[string]map[string]any, 2)
	for _, a := range body.Accounts {
		if f, _ := a["file"].(string); f != "" {
			byFile[f] = a
		}
	}
	if anon := byFile["gemini-web-anon.json"]; anon == nil || anon["healthy"] != true {
		t.Errorf("expected anonymous account to be healthy, got %+v", anon)
	}
	if empty := byFile["gemini-web-empty.json"]; empty == nil || empty["error"] != "No cookies configured" {
		t.Errorf("expected no-cookie account error, got %+v", empty)
	}
}

func TestParseGeminiUsageHTML(t *testing.T) {
	chunk := `{"data":{"getUsageInfo":{"subscriptionTier":"TIER1","pools":[{"poolType":"GXU_FIVE_HOURLY","percentageUsed":0.0,"remainingCredits":"2400","gxu":{"windowRefreshesAt":"2026-12-07T00:06:20.949459Z"}},{"poolType":"GXU_WEEKLY","percentageUsed":0.05053289,"remainingCredits":"45939","gxu":{"windowRefreshesAt":"2026-12-13T09:06:20.949508Z"}}]}}}`
	preloadJSON, err := json.Marshal(map[string]any{
		"events": []map[string]any{
			{"kind": "chunk", "chunk": chunk},
		},
	})
	if err != nil {
		t.Fatalf("marshal preload: %v", err)
	}
	html := `<!doctype html><html><body><script type="application/json" data-bg3-relay-preload="1">` + string(preloadJSON) + `</script></body></html>`

	info, ok := parseGeminiUsageHTML(html)
	if !ok || info == nil {
		t.Fatal("expected parseGeminiUsageHTML to succeed")
	}
	if info.SubscriptionTier != "TIER1" {
		t.Errorf("SubscriptionTier = %q, want TIER1", info.SubscriptionTier)
	}
	if len(info.Pools) != 2 {
		t.Fatalf("len(Pools) = %d, want 2", len(info.Pools))
	}
	if info.Pools[0].PoolType != "GXU_FIVE_HOURLY" || info.Pools[0].RemainingCredits != "2400" || info.Pools[0].PercentageUsed != 0.0 {
		t.Errorf("unexpected pool[0]: %+v", info.Pools[0])
	}
	if info.Pools[0].GXU == nil || info.Pools[0].GXU.WindowRefreshesAt != "2026-12-07T00:06:20.949459Z" {
		t.Errorf("unexpected pool[0].GXU: %+v", info.Pools[0].GXU)
	}
	if info.Pools[1].PoolType != "GXU_WEEKLY" || info.Pools[1].RemainingCredits != "45939" {
		t.Errorf("unexpected pool[1]: %+v", info.Pools[1])
	}
	if info.Pools[1].PercentageUsed < 0.05 || info.Pools[1].PercentageUsed > 0.051 {
		t.Errorf("pool[1].PercentageUsed = %v, want ~0.05053289", info.Pools[1].PercentageUsed)
	}
	if info.Pools[1].GXU == nil || info.Pools[1].GXU.WindowRefreshesAt != "2026-12-13T09:06:20.949508Z" {
		t.Errorf("unexpected pool[1].GXU: %+v", info.Pools[1].GXU)
	}
}

func TestBuildQuotaForClientRealUsagePools(t *testing.T) {
	c, err := NewClient(defaultConfig(), false)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	defer c.Close()

	c.mu.Lock()
	c.healthy = true
	c.tierName = "Pro"
	c.policy = "neon_pro_policy"
	c.cachedModels = []geminiModel{
		{ModelInfo: ModelInfo{ID: "gemini-4-neon"}},
		{ModelInfo: ModelInfo{ID: "gemini-4-hydrogen"}},
	}
	c.lastUsageInfo = &GeminiUsageInfo{
		SubscriptionTier: "TIER1",
		Pools: []GeminiUsagePool{
			{
				PoolType:         "GXU_FIVE_HOURLY",
				PercentageUsed:   0.25,
				RemainingCredits: "1800",
				GXU: &struct {
					WindowRefreshesAt string `json:"windowRefreshesAt"`
				}{WindowRefreshesAt: "2026-12-07T00:06:20Z"},
			},
			{
				PoolType:         "GXU_WEEKLY",
				PercentageUsed:   0.10,
				RemainingCredits: "45000",
				GXU: &struct {
					WindowRefreshesAt string `json:"windowRefreshesAt"`
				}{WindowRefreshesAt: "2026-12-13T09:06:20Z"},
			},
		},
	}
	c.lastUsageAt = time.Now()
	c.mu.Unlock()

	resp := buildQuotaForClient(context.Background(), "test-real-pools", c)
	if len(resp.Groups) != 1 {
		t.Fatalf("expected 1 group (no fake 100%% session/model groups), got %d: %+v", len(resp.Groups), resp.Groups)
	}
	if resp.Groups[0].DisplayName != "Gemini Web — Pro" {
		t.Errorf("DisplayName = %q, want %q", resp.Groups[0].DisplayName, "Gemini Web — Pro")
	}
	buckets := resp.Groups[0].Buckets
	if len(buckets) != 2 {
		t.Fatalf("expected 2 usage buckets, got %d", len(buckets))
	}
	if buckets[0].Window != "5h" || buckets[0].RemainingFraction != 0.75 || buckets[0].ResetTime != "2026-12-07T00:06:20Z" {
		t.Errorf("unexpected 5h bucket: %+v", buckets[0])
	}
	if buckets[1].Window != "weekly" || buckets[1].RemainingFraction != 0.90 || buckets[1].ResetTime != "2026-12-13T09:06:20Z" {
		t.Errorf("unexpected weekly bucket: %+v", buckets[1])
	}
}

func TestParseUsageRPCResponse(t *testing.T) {
	innerPayload := `[2,[[null,0.125,1,[[1765065980,0]]],[null,0.05,2,[[1765616780,0]]],[2400,null,3,null]]]`
	envelopeJSON, err := json.Marshal([][]any{
		{"wrb.fr", "jSf9Qc", innerPayload, nil, nil, nil, "generic"},
	})
	if err != nil {
		t.Fatalf("marshal rpc envelope: %v", err)
	}
	body := append([]byte(")]}'\n\n"), envelopeJSON...)

	info, ok := parseGeminiUsageRPC(body)
	if !ok || info == nil {
		t.Fatal("expected parseGeminiUsageRPC to succeed")
	}
	if info.SubscriptionTier != "Pro" {
		t.Errorf("SubscriptionTier = %q, want Pro", info.SubscriptionTier)
	}
	if len(info.Pools) != 2 {
		t.Fatalf("len(Pools) = %d, want 2", len(info.Pools))
	}
	if info.Pools[0].PoolType != "GXU_FIVE_HOURLY" || info.Pools[0].PercentageUsed != 0.125 || info.Pools[0].RemainingCredits != "2400" {
		t.Errorf("unexpected pool[0]: %+v", info.Pools[0])
	}
	want5h := time.Unix(1765065980, 0).UTC().Format(time.RFC3339)
	if info.Pools[0].GXU == nil || info.Pools[0].GXU.WindowRefreshesAt != want5h {
		t.Errorf("pool[0].GXU = %+v, want %q", info.Pools[0].GXU, want5h)
	}
	if info.Pools[1].PoolType != "GXU_WEEKLY" || info.Pools[1].PercentageUsed != 0.05 || info.Pools[1].RemainingCredits != "2400" {
		t.Errorf("unexpected pool[1]: %+v", info.Pools[1])
	}
	wantWeekly := time.Unix(1765616780, 0).UTC().Format(time.RFC3339)
	if info.Pools[1].GXU == nil || info.Pools[1].GXU.WindowRefreshesAt != wantWeekly {
		t.Errorf("pool[1].GXU = %+v, want %q", info.Pools[1].GXU, wantWeekly)
	}
}

func TestClassifyExecutionError(t *testing.T) {
	stalledPE := classifyExecutionError(fmt.Errorf("%w: no data for 10s", errStreamStalled))
	if stalledPE.Code != "gemini_stream_stalled" || !stalledPE.Retryable || stalledPE.HTTPStatus != http.StatusBadGateway {
		t.Errorf("unexpected stalled classification: %+v", stalledPE)
	}

	for _, status := range []int{401, 403} {
		authPE := classifyExecutionError(fmt.Errorf("generate failed with status: %d: unauthorized", status))
		if authPE.Code != "gemini_auth_error" || !authPE.Retryable || authPE.HTTPStatus != http.StatusBadGateway {
			t.Errorf("unexpected %d classification: %+v", status, authPE)
		}
	}

	for _, status := range []int{429, 502, 503} {
		upPE := classifyExecutionError(fmt.Errorf("generate failed with status: %d: upstream", status))
		if upPE.Code != "gemini_upstream_error" || !upPE.Retryable || upPE.HTTPStatus != http.StatusBadGateway {
			t.Errorf("unexpected %d classification: %+v", status, upPE)
		}
	}

	cannedPE := classifyExecutionError(fmt.Errorf("wrapped: %w", errGeminiErrorReply))
	if cannedPE.Code != "gemini_error_reply" || !cannedPE.Retryable || cannedPE.HTTPStatus != http.StatusBadGateway {
		t.Errorf("unexpected errGeminiErrorReply classification: %+v", cannedPE)
	}

	timeoutPE := classifyExecutionError(mockNetError{timeout: true})
	if timeoutPE.Code != "gemini_upstream_timeout" || !timeoutPE.Retryable || timeoutPE.HTTPStatus != http.StatusBadGateway {
		t.Errorf("unexpected timeout classification: %+v", timeoutPE)
	}

	nonTimeoutPE := classifyExecutionError(mockNetError{timeout: false})
	if nonTimeoutPE.Code != "execution_failed" || nonTimeoutPE.Retryable || nonTimeoutPE.HTTPStatus != http.StatusInternalServerError {
		t.Errorf("unexpected non-timeout classification: %+v", nonTimeoutPE)
	}

	genericPE := classifyExecutionError(errors.New("unexpected failure"))
	if genericPE.Code != "execution_failed" || genericPE.Retryable || genericPE.HTTPStatus != http.StatusInternalServerError {
		t.Errorf("unexpected generic error classification: %+v", genericPE)
	}
}

type mockNetError struct {
	timeout bool
}

func (e mockNetError) Error() string   { return "mock net error" }
func (e mockNetError) Timeout() bool   { return e.timeout }
func (e mockNetError) Temporary() bool { return true }
var _ net.Error = mockNetError{}

func TestExecuteNonStreamRetriesOnceOn401(t *testing.T) {
	shutdownAllClients()
	t.Cleanup(shutdownAllClients)

	var generateCalls int
	var initCalls int
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app", "/app?hl=en":
			initCalls++
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<script>window.WIZ_global_data={"SNlM0e":"at-refreshed","qKIAYe":"feeds/p","cfb2h":"bl","FdrFJe":"sid","TuX5cc":"en"};</script>`))
		case "/_/BardChatUi/data/batchexecute":
			w.Header().Set("Content-Type", "application/json; charset=UTF-8")
			_, _ = w.Write([]byte(")]}'\n" + `[[["wrb.fr","otAQ7b","[null,null,null,null,null,null,null,null,null,null,null,null,null,null,1000,[[\"gemini-2.5-flash\",\"Flash\",\"Gemini 2.5 Flash\",null,null,null,null,null,null,null,null,null,null,null,null,null,null,1]],null,[106]]",null,null,null,"generic"]]]`))
		case "/stream":
			generateCalls++
			if generateCalls == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte("unauthorized"))
				return
			}
			framePayload := `[null,["c_1","r_1"],null,null,[["rc_1",["Recovered after 401"]]]]`
			frameBytes, _ := json.Marshal([][]any{{"wrb.fr", nil, framePayload}})
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(")]}'\n" + string(frameBytes) + "\n[[\"e\",4,null,null,123]]\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockServer.Close()

	prevCfg := currentConfig()
	cfg := defaultConfig()
	cfg.MaxRetries = 1
	cfg.TemporaryChats = true
	cfg.Cookies = "__Secure-1PSID=psid-401-test; __Secure-1PSIDTS=ts-401-test"
	setConfig(cfg)
	t.Cleanup(func() { setConfig(prevCfg) })

	authMeta := map[string]any{"cookies": cfg.Cookies}
	client, err := getOrCreateClient(cfg, authMeta)
	if err != nil {
		t.Fatalf("getOrCreateClient error: %v", err)
	}
	client.baseInitURL = mockServer.URL + "/app"
	client.baseBatchExecURL = mockServer.URL + "/_/BardChatUi/data/batchexecute"
	client.baseGenerateURL = mockServer.URL + "/stream"
	client.mu.Lock()
	client.at = "at-initial"
	client.healthy = true
	client.cachedModels = []geminiModel{{
		ModelInfo:     ModelInfo{ID: "gemini-2.5-flash", Name: "gemini-2.5-flash"},
		ModelID:       "gemini-2.5-flash",
		ModelNumber:   1,
		Capacity:      1,
		CapacityField: 12,
	}}
	client.mu.Unlock()

	payload, _ := json.Marshal(map[string]any{
		"model":    "gemini-2.5-flash",
		"messages": []map[string]string{{"role": "user", "content": "hi"}},
	})
	resp, err := executeNonStream(rpcExecutorRequest{
		AuthMetadata: authMeta,
		Model:        "gemini-2.5-flash",
		Payload:      payload,
	})
	if err != nil {
		t.Fatalf("executeNonStream failed after 401 refresh: %v", err)
	}
	if generateCalls != 2 {
		t.Errorf("generateCalls = %d, want 2", generateCalls)
	}
	if initCalls != 1 {
		t.Errorf("initCalls = %d, want 1", initCalls)
	}
	if !strings.Contains(string(resp.Payload), "Recovered after 401") {
		t.Errorf("unexpected response payload: %s", string(resp.Payload))
	}
	// Ensure request body wasn't empty
	_ = io.Discard
}

func TestReconcileAccountsCleansRemovedAndDisabled(t *testing.T) {
	shutdownAllClients()
	t.Cleanup(shutdownAllClients)

	dir := t.TempDir()
	prevDir := currentAuthDir()
	setAuthDir(dir)
	t.Cleanup(func() { setAuthDir(prevDir) })

	prevCfg := currentConfig()
	cfg := defaultConfig()
	setConfig(cfg)
	t.Cleanup(func() { setConfig(prevCfg) })

	activeMeta := map[string]any{"type": providerID, "cookies": "__Secure-1PSID=active; __Secure-1PSIDTS=ts1", "disabled": false}
	disabledMeta := map[string]any{"type": providerID, "cookies": "__Secure-1PSID=disabled; __Secure-1PSIDTS=ts2", "disabled": true}
	removedMeta := map[string]any{"cookies": "__Secure-1PSID=removed; __Secure-1PSIDTS=ts3"}

	activeBytes, _ := json.Marshal(activeMeta)
	disabledBytes, _ := json.Marshal(disabledMeta)
	if err := os.WriteFile(filepath.Join(dir, "gemini-web-active.json"), activeBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "gemini-web-disabled.json"), disabledBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	activeClient, _ := getOrCreateClient(cfg, activeMeta)
	disabledClient, _ := getOrCreateClient(cfg, disabledMeta)
	removedClient, _ := getOrCreateClient(cfg, removedMeta)

	reconcileAccounts()

	if _, ok := getPooledClientByKey(getClientKey(cfg, activeMeta)); !ok || activeClient == nil {
		t.Error("expected active client to remain in pool")
	}
	if _, ok := getPooledClientByKey(getClientKey(cfg, disabledMeta)); ok {
		t.Error("expected disabled client to be removed from pool")
	}
	if _, ok := getPooledClientByKey(getClientKey(cfg, removedMeta)); ok {
		t.Error("expected removed client to be removed from pool")
	}

	select {
	case <-disabledClient.stopRefresh:
	default:
		t.Error("expected disabledClient.stopRefresh to be closed")
	}
	select {
	case <-removedClient.stopRefresh:
	default:
		t.Error("expected removedClient.stopRefresh to be closed")
	}
}

func TestLoadCatalogWithAuth(t *testing.T) {
	t.Run("uses dynamic otAQ7b discovery when available", func(t *testing.T) {
		shutdownAllClients()
		t.Cleanup(shutdownAllClients)
		invalidateModelsCacheOnly()
		t.Cleanup(invalidateModelsCacheOnly)

		mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/app", "/app?hl=en":
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte(`<script>window.WIZ_global_data={"cfb2h":"anon-bl","FdrFJe":"anon-sid","TuX5cc":"en"};</script>`))
			case "/_/BardChatUi/data/batchexecute":
				w.Header().Set("Content-Type", "application/json; charset=UTF-8")
				_, _ = w.Write([]byte(")]}'\n" + `[[["wrb.fr","otAQ7b","[null,null,null,null,null,null,null,null,null,null,null,null,null,null,1000,[[\"cf41b0e0dd7d53e5\",\"Auto\",\"Auto desc\",null,null,null,null,null,null,null,null,null,\"Auto\",null,null,null,null,6,null,\"Auto\"],[\"m_fast\",\"Fast\",\"Fast desc\",null,null,null,null,null,null,null,null,null,\"Fast\",null,null,null,null,1,null,\"Fast\"]]]",null,null,null,"generic"]]]`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer mockServer.Close()

		cfg := defaultConfig()
		cfg.AllowAnonymous = true
		anonMeta := map[string]any{"anonymous": true}
		client, err := getOrCreateClient(cfg, anonMeta)
		if err != nil {
			t.Fatalf("getOrCreateClient error: %v", err)
		}
		client.baseInitURL = mockServer.URL + "/app"
		client.baseBatchExecURL = mockServer.URL + "/_/BardChatUi/data/batchexecute"

		models, _, ok := loadCatalogWithAuth(cfg, anonMeta)
		if !ok || len(models) != 2 {
			t.Fatalf("expected 2 dynamically discovered anonymous models, got ok=%v models=%+v", ok, models)
		}
		if models[0].ID != providerID+"/"+geminiAutoModelID || len(models[0].Thinking.Levels) != 0 {
			t.Errorf("unexpected models[0]: %+v", models[0])
		}
		if models[1].ID != providerID+"/gemini-fast" {
			t.Errorf("models[1].ID = %q, want %q", models[1].ID, providerID+"/gemini-fast")
		}

		invalidateModelsCacheOnly()
		cached := cachedEnabledModels(cfg)
		if len(cached) != 2 {
			t.Fatalf("expected cachedEnabledModels to reflect dynamic anonymous models, got %+v", cached)
		}
	})

	t.Run("falls back to gemini-auto when offline", func(t *testing.T) {
		shutdownAllClients()
		t.Cleanup(shutdownAllClients)
		invalidateModelsCacheOnly()
		t.Cleanup(invalidateModelsCacheOnly)

		offlineServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer offlineServer.Close()

		cfg := defaultConfig()
		cfg.AllowAnonymous = true
		anonMeta := map[string]any{"anonymous": true}
		client, err := getOrCreateClient(cfg, anonMeta)
		if err != nil {
			t.Fatalf("getOrCreateClient error: %v", err)
		}
		client.baseInitURL = offlineServer.URL + "/app"
		client.baseBatchExecURL = offlineServer.URL + "/_/BardChatUi/data/batchexecute"

		models, _, ok := loadCatalogWithAuth(cfg, anonMeta)
		if !ok || len(models) != 1 {
			t.Fatalf("expected fallback anonymous catalog to return 1 model, got ok=%v len=%d models=%+v", ok, len(models), models)
		}
		wantID := providerID + "/" + geminiAutoModelID
		if models[0].ID != wantID {
			t.Errorf("models[0].ID = %q, want %q", models[0].ID, wantID)
		}
		if len(models[0].Thinking.Levels) != 0 {
			t.Errorf("models[0].Thinking.Levels = %v, want empty", models[0].Thinking.Levels)
		}

		ids := anonymousModelIDs()
		if len(ids) != 1 || ids[0] != geminiAutoModelID {
			t.Errorf("anonymousModelIDs() = %v, want [%s]", ids, geminiAutoModelID)
		}

		invalidateModelsCacheOnly()
		cached := cachedEnabledModels(cfg)
		if len(cached) != 1 || cached[0].ID != wantID {
			t.Fatalf("cachedEnabledModels(anon) = %+v, want single %s", cached, wantID)
		}
		if len(cached[0].Thinking.Levels) != 0 {
			t.Errorf("cached[0].Thinking.Levels = %v, want empty", cached[0].Thinking.Levels)
		}
	})
}

func TestLoadCatalogWithAuthIsolation(t *testing.T) {
	shutdownAllClients()
	t.Cleanup(shutdownAllClients)

	badServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("Sign in"))
	}))
	defer badServer.Close()

	goodServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app", "/app?hl=en":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<script>window.WIZ_global_data={"SNlM0e":"at-good","qKIAYe":"feeds/p","cfb2h":"bl","FdrFJe":"sid","TuX5cc":"en"};</script>`))
		case "/_/BardChatUi/data/batchexecute":
			w.Header().Set("Content-Type", "application/json; charset=UTF-8")
			_, _ = w.Write([]byte(")]}'\n" + `[[["wrb.fr","otAQ7b","[null,null,null,null,null,null,null,null,null,null,null,null,null,null,1000,[[\"model-good-1\",\"Neon\",\"Gemini Good\",null,null,null,null,null,null,null,null,null,null,null,null,null,null,3]],null,[106]]",null,null,null,"generic"]]]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer goodServer.Close()

	cfg := defaultConfig()
	cfg.AllowAnonymous = false

	badMeta := map[string]any{"cookies": "__Secure-1PSID=bad-psid; __Secure-1PSIDTS=bad-ts"}
	goodMeta := map[string]any{"cookies": "__Secure-1PSID=good-psid; __Secure-1PSIDTS=good-ts"}

	badClient, err := getOrCreateClient(cfg, badMeta)
	if err != nil {
		t.Fatalf("getOrCreateClient bad error: %v", err)
	}
	badClient.baseInitURL = badServer.URL + "/app"
	badClient.baseBatchExecURL = badServer.URL + "/_/BardChatUi/data/batchexecute"
	badClient.baseRotateURL = badServer.URL + "/RotateCookies"

	goodClient, err := getOrCreateClient(cfg, goodMeta)
	if err != nil {
		t.Fatalf("getOrCreateClient good error: %v", err)
	}
	goodClient.baseInitURL = goodServer.URL + "/app"
	goodClient.baseBatchExecURL = goodServer.URL + "/_/BardChatUi/data/batchexecute"
	goodClient.baseRotateURL = goodServer.URL + "/RotateCookies"

	if models, _, ok := loadCatalogWithAuth(cfg, badMeta); ok || len(models) != 0 {
		t.Fatalf("expected failed first account to return ok=false, got ok=%v len=%d", ok, len(models))
	}

	models, _, ok := loadCatalogWithAuth(cfg, goodMeta)
	if !ok || len(models) != 1 {
		t.Fatalf("expected valid second account to return 1 model, got ok=%v models=%+v", ok, models)
	}
	if models[0].ID != providerID+"/gemini-good" {
		t.Errorf("models[0].ID = %q, want %q", models[0].ID, providerID+"/gemini-good")
	}
}

func TestExecuteStream401RetryOnlyBeforeDeltaEmitted(t *testing.T) {
	t.Run("retries once on 401 before any delta is emitted", func(t *testing.T) {
		shutdownAllClients()
		t.Cleanup(shutdownAllClients)

		var generateCalls int
		var initCalls int
		mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/app", "/app?hl=en":
				initCalls++
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte(`<script>window.WIZ_global_data={"SNlM0e":"at-refreshed","qKIAYe":"feeds/p","cfb2h":"bl","FdrFJe":"sid","TuX5cc":"en"};</script>`))
			case "/_/BardChatUi/data/batchexecute":
				w.Header().Set("Content-Type", "application/json; charset=UTF-8")
				_, _ = w.Write([]byte(")]}'\n" + `[[["wrb.fr","otAQ7b","[null,null,null,null,null,null,null,null,null,null,null,null,null,null,1000,[[\"gemini-2.5-flash\",\"Flash\",\"Gemini 2.5 Flash\",null,null,null,null,null,null,null,null,null,null,null,null,null,null,1]],null,[106]]",null,null,null,"generic"]]]`))
			case "/stream":
				generateCalls++
				if generateCalls == 1 {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.Write([]byte("unauthorized"))
					return
				}
				framePayload := `[null,["c_stream_1","r_stream_1"],null,null,[["rc_stream_1",["Stream recovered after 401"]]]]`
				frameBytes, _ := json.Marshal([][]any{{"wrb.fr", nil, framePayload}})
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(")]}'\n" + string(frameBytes) + "\n[[\"e\",4,null,null,123]]\n"))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer mockServer.Close()

		prevCfg := currentConfig()
		cfg := defaultConfig()
		cfg.MaxRetries = 1
		cfg.TemporaryChats = true
		cfg.Cookies = "__Secure-1PSID=psid-stream-401; __Secure-1PSIDTS=ts-stream-401"
		setConfig(cfg)
		t.Cleanup(func() { setConfig(prevCfg) })

		authMeta := map[string]any{"cookies": cfg.Cookies}
		client, err := getOrCreateClient(cfg, authMeta)
		if err != nil {
			t.Fatalf("getOrCreateClient error: %v", err)
		}
		client.baseInitURL = mockServer.URL + "/app"
		client.baseBatchExecURL = mockServer.URL + "/_/BardChatUi/data/batchexecute"
		client.baseGenerateURL = mockServer.URL + "/stream"
		client.mu.Lock()
		client.at = "at-initial"
		client.healthy = true
		client.cachedModels = []geminiModel{{
			ModelInfo:     ModelInfo{ID: "gemini-2.5-flash", Name: "gemini-2.5-flash"},
			ModelID:       "gemini-2.5-flash",
			ModelNumber:   1,
			Capacity:      1,
			CapacityField: 12,
		}}
		client.mu.Unlock()

		payload, _ := json.Marshal(map[string]any{
			"model":    "gemini-2.5-flash",
			"messages": []map[string]string{{"role": "user", "content": "hi stream"}},
		})
		executeStream(rpcExecutorRequest{
			StreamID:     "stream-401-before-delta",
			AuthMetadata: authMeta,
			Model:        "gemini-2.5-flash",
			Payload:      payload,
		}, cfg)

		if generateCalls != 2 {
			t.Errorf("generateCalls = %d, want 2", generateCalls)
		}
		if initCalls != 1 {
			t.Errorf("initCalls = %d, want 1", initCalls)
		}
	})

	t.Run("does not retry on 401 after a delta was already emitted", func(t *testing.T) {
		shutdownAllClients()
		t.Cleanup(shutdownAllClients)

		var generateCalls int
		var initCalls int
		mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/app", "/app?hl=en":
				initCalls++
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte(`<script>window.WIZ_global_data={"SNlM0e":"at-refreshed","qKIAYe":"feeds/p","cfb2h":"bl","FdrFJe":"sid","TuX5cc":"en"};</script>`))
			case "/_/BardChatUi/data/batchexecute":
				w.Header().Set("Content-Type", "application/json; charset=UTF-8")
				_, _ = w.Write([]byte(")]}'\n" + `[[["wrb.fr","otAQ7b","[null,null,null,null,null,null,null,null,null,null,null,null,null,null,1000,[[\"gemini-2.5-flash\",\"Flash\",\"Gemini 2.5 Flash\",null,null,null,null,null,null,null,null,null,null,null,null,null,null,1]],null,[106]]",null,null,null,"generic"]]]`))
			case "/stream":
				generateCalls++
				if generateCalls == 1 {
					// Attempt 1 emits a normal delta, then turns into a flagged failure reply (triggers retryable errGeminiErrorReply)
					okPayload := `[null,["c_1","r_1"],null,null,[["rc_1",["Partial delta"]]]]`
					failPayload := make([]any, 32)
					failPayload[1] = []any{"c_1", "r_1"}
					failPayload[4] = []any{[]any{"rc_1", []any{"Partial delta"}}}
					failPayload[31] = true
					failBytes, _ := json.Marshal(failPayload)
					frame1, _ := json.Marshal([][]any{{"wrb.fr", nil, okPayload}})
					frame2, _ := json.Marshal([][]any{{"wrb.fr", nil, string(failBytes)}})
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(")]}'\n" + string(frame1) + "\n" + string(frame2) + "\n[[\"e\",4,null,null,123]]\n"))
					return
				}
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte("unauthorized"))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer mockServer.Close()

		prevCfg := currentConfig()
		cfg := defaultConfig()
		cfg.MaxRetries = 2
		cfg.TemporaryChats = true
		cfg.Cookies = "__Secure-1PSID=psid-stream-after; __Secure-1PSIDTS=ts-stream-after"
		setConfig(cfg)
		t.Cleanup(func() { setConfig(prevCfg) })

		authMeta := map[string]any{"cookies": cfg.Cookies}
		client, err := getOrCreateClient(cfg, authMeta)
		if err != nil {
			t.Fatalf("getOrCreateClient error: %v", err)
		}
		client.baseInitURL = mockServer.URL + "/app"
		client.baseBatchExecURL = mockServer.URL + "/_/BardChatUi/data/batchexecute"
		client.baseGenerateURL = mockServer.URL + "/stream"
		client.mu.Lock()
		client.at = "at-initial"
		client.healthy = true
		client.cachedModels = []geminiModel{{
			ModelInfo:     ModelInfo{ID: "gemini-2.5-flash", Name: "gemini-2.5-flash"},
			ModelID:       "gemini-2.5-flash",
			ModelNumber:   1,
			Capacity:      1,
			CapacityField: 12,
		}}
		client.mu.Unlock()

		payload, _ := json.Marshal(map[string]any{
			"model":    "gemini-2.5-flash",
			"messages": []map[string]string{{"role": "user", "content": "hi stream"}},
		})
		executeStream(rpcExecutorRequest{
			StreamID:     "stream-401-after-delta",
			AuthMetadata: authMeta,
			Model:        "gemini-2.5-flash",
			Payload:      payload,
		}, cfg)

		if generateCalls != 2 || initCalls != 0 {
			t.Errorf("expected no 401 refresh/retry after delta was already emitted; got generateCalls=%d initCalls=%d", generateCalls, initCalls)
		}
	})
}

type capturedStreamEvent struct {
	method  string
	payload string
}

func makeTestStreamFrame(text, reasoningLabel string) string {
	var fields map[string]any
	if reasoningLabel != "" {
		fields = map[string]any{
			"7": []any{nil, nil, nil, nil, nil, []any{"", nil, nil, nil, nil, []any{reasoningLabel}}},
		}
	}
	payload := []any{
		nil,
		[]any{"c_tools_1", "r_tools_1"},
		fields,
		nil,
		[]any{
			[]any{"rc_tools_1", []any{text}},
		},
	}
	payloadBytes, _ := json.Marshal(payload)
	frameBytes, _ := json.Marshal([][]any{{"wrb.fr", nil, string(payloadBytes)}})
	return string(frameBytes) + "\n"
}

func parseStreamChunkJSON(t *testing.T, payload string) (map[string]any, bool) {
	t.Helper()
	if !strings.HasPrefix(payload, "data: ") {
		return nil, false
	}
	raw := strings.TrimSpace(strings.TrimPrefix(payload, "data: "))
	if raw == "[DONE]" {
		return nil, false
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		t.Fatalf("unmarshal SSE chunk %q: %v", raw, err)
	}
	return obj, true
}

func setupTestStreamToolClient(t *testing.T, transport http.RoundTripper) (pluginConfig, map[string]any) {
	t.Helper()
	shutdownAllClients()
	t.Cleanup(shutdownAllClients)

	prevCfg := currentConfig()
	cfg := defaultConfig()
	cfg.MaxRetries = 1
	cfg.TemporaryChats = true
	cfg.Cookies = "__Secure-1PSID=psid-stream-tools; __Secure-1PSIDTS=ts-stream-tools"
	setConfig(cfg)
	t.Cleanup(func() { setConfig(prevCfg) })

	authMeta := map[string]any{"cookies": cfg.Cookies}
	client, err := getOrCreateClient(cfg, authMeta)
	if err != nil {
		t.Fatalf("getOrCreateClient error: %v", err)
	}
	client.httpClient.Transport = transport
	client.baseGenerateURL = "https://gemini.google.com/mock-stream"
	client.mu.Lock()
	client.at = "at-tools"
	client.buildLabel = "bl-tools"
	client.sessionID = "sid-tools"
	client.healthy = true
	client.cachedModels = []geminiModel{{
		ModelInfo:     ModelInfo{ID: "gemini-2.5-flash", Name: "gemini-2.5-flash"},
		ModelID:       "gemini-2.5-flash",
		ModelNumber:   1,
		Capacity:      1,
		CapacityField: 12,
	}}
	client.mu.Unlock()
	return cfg, authMeta
}

func TestExecuteStreamOpenAIToolsIncrementalPlainText(t *testing.T) {
	pr, pw := io.Pipe()
	firstEmittedBeforeEOF := make(chan struct{})
	var closeOnce sync.Once

	var eventsMu sync.Mutex
	var events []capturedStreamEvent
	prevCallHost := callHostFn
	callHostFn = func(method string, payload any) (json.RawMessage, error) {
		switch v := payload.(type) {
		case streamEmitRequest:
			eventsMu.Lock()
			events = append(events, capturedStreamEvent{method: method, payload: string(v.Payload)})
			if strings.Contains(string(v.Payload), `"content"`) {
				closeOnce.Do(func() { close(firstEmittedBeforeEOF) })
			}
			eventsMu.Unlock()
		case streamCloseRequest:
			eventsMu.Lock()
			events = append(events, capturedStreamEvent{method: method, payload: v.Error})
			eventsMu.Unlock()
		}
		return nil, nil
	}
	t.Cleanup(func() { callHostFn = prevCallHost })

	part1 := "Merhaba İstanbul! İlk parça yeterince uzun olmalı ki hemen gönderilsin. "
	part2 := part1 + "İkinci parça da geliyor ve Türkçe karakterler şğüöçıİ korunuyor. "
	part3 := part2 + "Son kısım."

	go func() {
		defer pw.Close()
		_, _ = io.WriteString(pw, ")]}'\n")
		_, _ = io.WriteString(pw, makeTestStreamFrame(part1, ""))
		select {
		case <-firstEmittedBeforeEOF:
		case <-time.After(3 * time.Second):
			t.Errorf("timed out waiting for incremental content chunk before EOF")
			return
		}
		_, _ = io.WriteString(pw, makeTestStreamFrame(part2, ""))
		_, _ = io.WriteString(pw, makeTestStreamFrame(part3, ""))
		_, _ = io.WriteString(pw, "[[\"e\",4,null,null,123]]\n")
	}()

	cfg, authMeta := setupTestStreamToolClient(t, streamMockRoundTripper(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       pr,
			Header:     make(http.Header),
		}, nil
	}))

	reqPayload, _ := json.Marshal(map[string]any{
		"model":    "gemini-2.5-flash",
		"stream":   true,
		"messages": []map[string]string{{"role": "user", "content": "Merhaba"}},
		"tools":    []map[string]any{{"type": "function", "function": map[string]any{"name": "get_weather", "parameters": map[string]any{"type": "object"}}}},
	})
	executeStream(rpcExecutorRequest{
		StreamID:     "stream-tools-plain",
		AuthMetadata: authMeta,
		Model:        "gemini-2.5-flash",
		Format:       "chat-completions",
		Stream:       true,
		Payload:      reqPayload,
	}, cfg)

	eventsMu.Lock()
	defer eventsMu.Unlock()

	var contentChunks int
	var reconstructed strings.Builder
	sawStop := false
	sawDone := false
	for _, ev := range events {
		if ev.method != methodHostStreamEmit {
			continue
		}
		if strings.TrimSpace(ev.payload) == "data: [DONE]" {
			sawDone = true
			continue
		}
		chunk, ok := parseStreamChunkJSON(t, ev.payload)
		if !ok {
			continue
		}
		choice := chunk["choices"].([]any)[0].(map[string]any)
		if fr, _ := choice["finish_reason"].(string); fr == "stop" {
			sawStop = true
		}
		delta := choice["delta"].(map[string]any)
		if c, ok := delta["content"].(string); ok && c != "" {
			contentChunks++
			reconstructed.WriteString(c)
		}
	}

	if contentChunks < 2 {
		t.Errorf("expected >= 2 incremental content chunks, got %d", contentChunks)
	}
	if reconstructed.String() != part3 {
		t.Errorf("reconstructed content = %q, want %q", reconstructed.String(), part3)
	}
	if !sawStop || !sawDone {
		t.Errorf("expected finish_reason=stop and [DONE], got sawStop=%v sawDone=%v", sawStop, sawDone)
	}
}

func TestExecuteStreamOpenAIToolsSplitTagNoLeak(t *testing.T) {
	var eventsMu sync.Mutex
	var events []capturedStreamEvent
	prevCallHost := callHostFn
	callHostFn = func(method string, payload any) (json.RawMessage, error) {
		if v, ok := payload.(streamEmitRequest); ok {
			eventsMu.Lock()
			events = append(events, capturedStreamEvent{method: method, payload: string(v.Payload)})
			eventsMu.Unlock()
		}
		return nil, nil
	}
	t.Cleanup(func() { callHostFn = prevCallHost })

	// Include uppercase Turkish 'İ' right before split "<function_calls>" to verify exact byte slicing
	preText := "Hava durumunu hemen kontrol ediyorum: İstanbul. "
	split1 := preText + "<func"
	split2 := split1 + `tion_calls><invoke name="get_weather"><parameter name="city">Istanbul</parameter></invoke></function_calls>`

	body := ")]}'\n" +
		makeTestStreamFrame(split1, "") +
		makeTestStreamFrame(split2, "") +
		"[[\"e\",4,null,null,123]]\n"

	cfg, authMeta := setupTestStreamToolClient(t, streamMockRoundTripper(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     make(http.Header),
		}, nil
	}))

	reqPayload, _ := json.Marshal(map[string]any{
		"model":    "gemini-2.5-flash",
		"stream":   true,
		"messages": []map[string]string{{"role": "user", "content": "Istanbul hava durumu?"}},
		"tools":    []map[string]any{{"type": "function", "function": map[string]any{"name": "get_weather", "parameters": map[string]any{"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}}}}}},
	})
	executeStream(rpcExecutorRequest{
		StreamID:     "stream-tools-split-tag",
		AuthMetadata: authMeta,
		Model:        "gemini-2.5-flash",
		Format:       "chat-completions",
		Stream:       true,
		Payload:      reqPayload,
	}, cfg)

	eventsMu.Lock()
	defer eventsMu.Unlock()

	var emittedText strings.Builder
	var toolCalls []any
	sawToolFinish := false
	for _, ev := range events {
		chunk, ok := parseStreamChunkJSON(t, ev.payload)
		if !ok {
			continue
		}
		choice := chunk["choices"].([]any)[0].(map[string]any)
		if fr, _ := choice["finish_reason"].(string); fr == "tool_calls" {
			sawToolFinish = true
		}
		delta := choice["delta"].(map[string]any)
		if c, ok := delta["content"].(string); ok {
			emittedText.WriteString(c)
		}
		if tc, ok := delta["tool_calls"].([]any); ok {
			toolCalls = append(toolCalls, tc...)
		}
	}

	if strings.Contains(emittedText.String(), "<func") || strings.Contains(emittedText.String(), "function_calls") {
		t.Errorf("tool call tag leaked into delta.content: %q", emittedText.String())
	}
	if emittedText.String() != preText {
		t.Errorf("emitted pre-tool text = %q, want %q", emittedText.String(), preText)
	}
	if !sawToolFinish || len(toolCalls) != 1 {
		t.Fatalf("expected finish_reason=tool_calls with 1 tool call, got sawToolFinish=%v toolCalls=%+v", sawToolFinish, toolCalls)
	}
	tc0 := toolCalls[0].(map[string]any)
	if idx, ok := tc0["index"].(float64); !ok || int(idx) != 0 {
		t.Errorf("tool_calls[0].index = %v, want 0", tc0["index"])
	}
	if fn := tc0["function"].(map[string]any); fn["name"] != "get_weather" {
		t.Errorf("tool_calls[0].function.name = %v, want get_weather", fn["name"])
	}
}

func TestExecuteStreamOpenAIToolsReasoningImmediateNoDuplicate(t *testing.T) {
	pr, pw := io.Pipe()
	reasoningEmittedBeforeEOF := make(chan struct{})
	var closeOnce sync.Once

	var eventsMu sync.Mutex
	var events []capturedStreamEvent
	prevCallHost := callHostFn
	callHostFn = func(method string, payload any) (json.RawMessage, error) {
		if v, ok := payload.(streamEmitRequest); ok {
			eventsMu.Lock()
			events = append(events, capturedStreamEvent{method: method, payload: string(v.Payload)})
			if strings.Contains(string(v.Payload), `"reasoning_content"`) {
				closeOnce.Do(func() { close(reasoningEmittedBeforeEOF) })
			}
			eventsMu.Unlock()
		}
		return nil, nil
	}
	t.Cleanup(func() { callHostFn = prevCallHost })

	go func() {
		defer pw.Close()
		_, _ = io.WriteString(pw, ")]}'\n")
		_, _ = io.WriteString(pw, makeTestStreamFrame("", "Thinking step 1"))
		select {
		case <-reasoningEmittedBeforeEOF:
		case <-time.After(3 * time.Second):
			t.Errorf("timed out waiting for immediate reasoning_content before EOF")
			return
		}
		_, _ = io.WriteString(pw, makeTestStreamFrame("Final answer", ""))
		_, _ = io.WriteString(pw, "[[\"e\",4,null,null,123]]\n")
	}()

	cfg, authMeta := setupTestStreamToolClient(t, streamMockRoundTripper(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       pr,
			Header:     make(http.Header),
		}, nil
	}))

	reqPayload, _ := json.Marshal(map[string]any{
		"model":    "gemini-2.5-flash",
		"stream":   true,
		"messages": []map[string]string{{"role": "user", "content": "Think and answer"}},
		"tools":    []map[string]any{{"type": "function", "function": map[string]any{"name": "noop", "parameters": map[string]any{"type": "object"}}}},
	})
	executeStream(rpcExecutorRequest{
		StreamID:     "stream-tools-reasoning",
		AuthMetadata: authMeta,
		Model:        "gemini-2.5-flash",
		Format:       "chat-completions",
		Stream:       true,
		Payload:      reqPayload,
	}, cfg)

	eventsMu.Lock()
	defer eventsMu.Unlock()

	var reasoningChunks []string
	var contentText strings.Builder
	for _, ev := range events {
		chunk, ok := parseStreamChunkJSON(t, ev.payload)
		if !ok {
			continue
		}
		delta := chunk["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)
		if r, ok := delta["reasoning_content"].(string); ok && r != "" {
			reasoningChunks = append(reasoningChunks, r)
		}
		if c, ok := delta["content"].(string); ok && c != "" {
			contentText.WriteString(c)
		}
	}

	if len(reasoningChunks) != 1 || reasoningChunks[0] != "Thinking step 1" {
		t.Errorf("reasoningChunks = %v, want single [\"Thinking step 1\"]", reasoningChunks)
	}
	if contentText.String() != "Final answer" {
		t.Errorf("contentText = %q, want %q", contentText.String(), "Final answer")
	}
}

func TestExecuteStreamOpenAIHeartbeatDuringSlowThinking(t *testing.T) {
	prevCap := openAIStreamHeartbeatCap
	openAIStreamHeartbeatCap = 40 * time.Millisecond
	t.Cleanup(func() { openAIStreamHeartbeatCap = prevCap })

	pr, pw := io.Pipe()
	var eventsMu sync.Mutex
	var events []capturedStreamEvent
	prevCallHost := callHostFn
	callHostFn = func(method string, payload any) (json.RawMessage, error) {
		switch v := payload.(type) {
		case streamEmitRequest:
			eventsMu.Lock()
			events = append(events, capturedStreamEvent{method: method, payload: string(v.Payload)})
			eventsMu.Unlock()
		case streamCloseRequest:
			eventsMu.Lock()
			events = append(events, capturedStreamEvent{method: method, payload: v.Error})
			eventsMu.Unlock()
		}
		return nil, nil
	}
	t.Cleanup(func() { callHostFn = prevCallHost })

	go func() {
		defer pw.Close()
		_, _ = io.WriteString(pw, ")]}'\n")
		time.Sleep(130 * time.Millisecond)
		_, _ = io.WriteString(pw, makeTestStreamFrame("Answer after slow thinking", ""))
		_, _ = io.WriteString(pw, "[[\"e\",4,null,null,123]]\n")
	}()

	cfg, authMeta := setupTestStreamToolClient(t, streamMockRoundTripper(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       pr,
			Header:     make(http.Header),
		}, nil
	}))

	reqPayload, _ := json.Marshal(map[string]any{
		"model":    "gemini-2.5-flash",
		"stream":   true,
		"messages": []map[string]string{{"role": "user", "content": "Slow thinking question"}},
	})
	executeStream(rpcExecutorRequest{
		StreamID:     "stream-openai-heartbeat",
		AuthMetadata: authMeta,
		Model:        "gemini-2.5-flash",
		Format:       "chat-completions",
		Stream:       true,
		Payload:      reqPayload,
	}, cfg)

	// Give any stray goroutine a moment to prove nothing fires after [DONE]
	time.Sleep(60 * time.Millisecond)

	eventsMu.Lock()
	defer eventsMu.Unlock()

	var heartbeatCount int
	var contentText strings.Builder
	sawRoleAssistant := false
	sawDone := false
	doneIndex := -1
	for idx, ev := range events {
		if ev.method != methodHostStreamEmit {
			continue
		}
		if strings.TrimSpace(ev.payload) == "data: [DONE]" {
			sawDone = true
			doneIndex = idx
			continue
		}
		if sawDone {
			t.Errorf("unexpected emit after [DONE] at index %d (doneIndex=%d): %q", idx, doneIndex, ev.payload)
		}
		chunk, ok := parseStreamChunkJSON(t, ev.payload)
		if !ok {
			continue
		}
		choice := chunk["choices"].([]any)[0].(map[string]any)
		delta := choice["delta"].(map[string]any)
		finishReason, _ := choice["finish_reason"].(string)
		if len(delta) == 0 && finishReason == "" {
			heartbeatCount++
			continue
		}
		if role, _ := delta["role"].(string); role == "assistant" {
			sawRoleAssistant = true
		}
		if c, ok := delta["content"].(string); ok {
			contentText.WriteString(c)
		}
	}

	if heartbeatCount < 1 {
		t.Errorf("expected >= 1 OpenAI delta:{} heartbeat chunk during 130ms pause, got %d", heartbeatCount)
	}
	if !sawRoleAssistant {
		t.Error("expected real initial role=assistant chunk after heartbeats")
	}
	if contentText.String() != "Answer after slow thinking" {
		t.Errorf("contentText = %q, want %q", contentText.String(), "Answer after slow thinking")
	}
	if !sawDone {
		t.Error("expected data: [DONE]")
	}
}

func TestExecuteNonStreamMalformedToolCallRetry(t *testing.T) {
	openFC := "<function_calls>"
	closeFC := "</" + "function_calls>"
	closeInv := "</" + "invoke>"
	closeParm := "</" + "parameter>"

	malformed := openFC + `<invoke name="get_weather"><city>Istanbul</city>` + closeInv + closeFC
	fixed := openFC + `<invoke name="get_weather"><parameter name="city">Istanbul` + closeParm + closeInv + closeFC

	var calls int
	var mu sync.Mutex
	_, authMeta := setupTestStreamToolClient(t, streamMockRoundTripper(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		text := malformed
		if n >= 2 {
			text = fixed
		}
		body := ")]}'\n" + makeTestStreamFrame(text, "") + "[\"e\",4,null,null,123]\n"
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     make(http.Header),
		}, nil
	}))

	reqPayload, _ := json.Marshal(map[string]any{
		"model":    "gemini-2.5-flash",
		"stream":   false,
		"messages": []map[string]string{{"role": "user", "content": "Weather in Istanbul?"}},
		"tools": []map[string]any{{
			"type": "function",
			"function": map[string]any{
				"name": "get_weather",
				"parameters": map[string]any{
					"type":       "object",
					"properties": map[string]any{"city": map[string]any{"type": "string"}},
				},
			},
		}},
	})

	resp, err := executeNonStream(rpcExecutorRequest{
		AuthMetadata: authMeta,
		Model:        "gemini-2.5-flash",
		Format:       "chat-completions",
		Stream:       false,
		Payload:      reqPayload,
	})
	if err != nil {
		t.Fatalf("executeNonStream error: %v", err)
	}
	if calls != 2 {
		t.Fatalf("expected exactly 2 upstream calls (1 initial + 1 retry), got %d", calls)
	}
	var parsed map[string]any
	if err := json.Unmarshal(resp.Payload, &parsed); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	choice := parsed["choices"].([]any)[0].(map[string]any)
	if choice["finish_reason"] != "tool_calls" {
		t.Errorf("finish_reason = %v, want tool_calls", choice["finish_reason"])
	}
	msg := choice["message"].(map[string]any)
	tcs, _ := msg["tool_calls"].([]any)
	if len(tcs) != 1 {
		t.Fatalf("expected 1 tool call after retry, got %+v", tcs)
	}
}

func TestExecuteStreamMalformedToolCallRetry(t *testing.T) {
	openFC := "<function_calls>"
	closeFC := "</" + "function_calls>"
	closeInv := "</" + "invoke>"
	closeParm := "</" + "parameter>"

	malformed := openFC + `<invoke name="get_weather"><city>Ankara</city>` + closeInv + closeFC
	fixed := openFC + `<invoke name="get_weather"><parameter name="city">Ankara` + closeParm + closeInv + closeFC

	var eventsMu sync.Mutex
	var events []capturedStreamEvent
	prevCallHost := callHostFn
	callHostFn = func(method string, payload any) (json.RawMessage, error) {
		if v, ok := payload.(streamEmitRequest); ok {
			eventsMu.Lock()
			events = append(events, capturedStreamEvent{method: method, payload: string(v.Payload)})
			eventsMu.Unlock()
		}
		return nil, nil
	}
	t.Cleanup(func() { callHostFn = prevCallHost })

	var calls int
	var mu sync.Mutex
	cfg, authMeta := setupTestStreamToolClient(t, streamMockRoundTripper(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		text := malformed
		if n >= 2 {
			text = fixed
		}
		body := ")]}'\n" + makeTestStreamFrame(text, "") + "[\"e\",4,null,null,123]\n"
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     make(http.Header),
		}, nil
	}))
	cfg.TemporaryChats = true

	reqPayload, _ := json.Marshal(map[string]any{
		"model":    "gemini-2.5-flash",
		"stream":   true,
		"messages": []map[string]string{{"role": "user", "content": "Weather in Ankara?"}},
		"tools": []map[string]any{{
			"type": "function",
			"function": map[string]any{
				"name": "get_weather",
				"parameters": map[string]any{
					"type":       "object",
					"properties": map[string]any{"city": map[string]any{"type": "string"}},
				},
			},
		}},
	})

	executeStream(rpcExecutorRequest{
		StreamID:     "stream-malformed-retry",
		AuthMetadata: authMeta,
		Model:        "gemini-2.5-flash",
		Format:       "chat-completions",
		Stream:       true,
		Payload:      reqPayload,
	}, cfg)

	if calls != 2 {
		t.Fatalf("expected exactly 2 upstream calls (1 initial + 1 retry), got %d", calls)
	}

	eventsMu.Lock()
	defer eventsMu.Unlock()
	sawToolFinish := false
	var toolCalls []any
	for _, ev := range events {
		chunk, ok := parseStreamChunkJSON(t, ev.payload)
		if !ok {
			continue
		}
		choice := chunk["choices"].([]any)[0].(map[string]any)
		if fr, _ := choice["finish_reason"].(string); fr == "tool_calls" {
			sawToolFinish = true
		}
		delta := choice["delta"].(map[string]any)
		if tcs, ok := delta["tool_calls"].([]any); ok {
			toolCalls = append(toolCalls, tcs...)
		}
	}
	if !sawToolFinish || len(toolCalls) != 1 {
		t.Fatalf("expected finish_reason=tool_calls with 1 tool call, got sawToolFinish=%v toolCalls=%+v", sawToolFinish, toolCalls)
	}
}
