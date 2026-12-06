package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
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
		"type":             providerID,
		"email":            "test@example.com",
		"label":            "Test Account",
		"disabled":         false,
		"anonymous":        false,
		"auth_user":        "2",
		"proxy":            "http://proxy:8080",
		"secure_1psid":     "psid123",
		"secure_1psidts":   "psidts456",
		"cookies":          "__Secure-1PSID=psid123; __Secure-1PSIDTS=psidts456",
	}
	authFileBytes, _ := json.Marshal(authFile)

	request := map[string]any{
		"provider":  providerID,
		"FileName":  "gemini-web-test.json",
		"RawJSON":   authFileBytes,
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
		"provider":  providerID,
		"FileName":  "other.json",
		"RawJSON":   authFileBytes,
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
		"type":      providerID,
		"email":     "test@example.com",
		"label":     "Test Account",
		"disabled":  false,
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
		"Scheduler":                  false,
		"SchedulerAcrossPriorities":  false,
		"RequestInterceptor":         false,
		"ModelRegistrar":             true,
		"ModelProvider":              true,
		"ModelRouter":                true,
		"Executor":                   true,
		"ExecutorModelScope":         "oauth",
		"ExecutorInputFormats":       []string{"chat-completions", "responses", "anthropic", "gemini"},
		"ExecutorOutputFormats":      []string{"chat-completions", "responses", "anthropic", "gemini"},
		"ManagementAPI":              true,
		"QuotaProvider":              true,
		"AuthProvider":               true,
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