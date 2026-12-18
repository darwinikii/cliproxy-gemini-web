package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

//go:embed accounts_page.html
var accountsPageHTML []byte

func jsonErrorBody(message string) []byte {
	body, _ := json.Marshal(map[string]string{"error": message})
	return body
}

type authData struct {
	Provider         string            `json:"Provider,omitempty"`
	ID               string            `json:"ID,omitempty"`
	FileName         string            `json:"FileName,omitempty"`
	Label            string            `json:"Label,omitempty"`
	Disabled         bool              `json:"Disabled,omitempty"`
	StorageJSON      []byte            `json:"StorageJSON,omitempty"`
	Metadata         map[string]any    `json:"Metadata,omitempty"`
	Attributes       map[string]string `json:"Attributes,omitempty"`
	NextRefreshAfter time.Time         `json:"NextRefreshAfter,omitempty"`
}

type hostConfigSummary struct {
	AuthDir string `json:"AuthDir"`
}

type authParseRequest struct {
	Provider string            `json:"Provider"`
	FileName string            `json:"FileName"`
	RawJSON  []byte            `json:"RawJSON"`
	Host     hostConfigSummary `json:"Host"`
}

type authParseResponse struct {
	Handled bool     `json:"Handled"`
	Auth    authData `json:"Auth,omitempty"`
}

type authRefreshRequest struct {
	StorageJSON []byte         `json:"StorageJSON"`
	Metadata    map[string]any `json:"Metadata"`
}

type authRefreshResponse struct {
	Auth             authData  `json:"Auth"`
	NextRefreshAfter time.Time `json:"NextRefreshAfter"`
}

type managementRequest struct {
	Method  string              `json:"Method"`
	Path    string              `json:"Path"`
	Query   map[string][]string `json:"Query"`
	Headers http.Header         `json:"Headers"`
	Body    []byte              `json:"Body"`
}

type managementResponse struct {
	StatusCode int         `json:"StatusCode"`
	Headers    http.Header `json:"Headers,omitempty"`
	Body       []byte      `json:"Body,omitempty"`
}

type managementRoute struct {
	Method      string
	Path        string
	Description string
}

type resourceRoute struct {
	Path        string
	Menu        string
	Description string
}

type managementRegistrationResponse struct {
	Routes    []managementRoute `json:"routes,omitempty"`
	Resources []resourceRoute   `json:"resources,omitempty"`
}

const (
	accountsResourcePath   = "/accounts"
	managementStatusPath   = "/v0/management/gemini-web/status"
	managementAccountsPath = "/v0/management/gemini-web/accounts"
	managementCookiesPath  = "/v0/management/gemini-web/cookies"
	managementRefreshPath  = "/v0/management/gemini-web/refresh"
	managementQuotaPath    = "/v0/management/gemini-web/quota"
)

func parseGeminiWebAuth(req authParseRequest) authParseResponse {
	var meta map[string]any
	if err := json.Unmarshal(req.RawJSON, &meta); err != nil || meta == nil {
		return authParseResponse{}
	}
	if typ, _ := meta["type"].(string); !strings.EqualFold(typ, providerID) {
		return authParseResponse{}
	}

	rememberAuthDir(req.Host.AuthDir)

	raw, _ := json.Marshal(meta)
	label, _ := meta["label"].(string)
	if label == "" {
		label, _ = meta["email"].(string)
	}
	disabled, _ := meta["disabled"].(bool)

	var attributes map[string]string
	psid, _ := meta["secure_1psid"].(string)
	cookies, _ := meta["cookies"].(string)
	fingerprint := ""
	if psid != "" {
		sum := sha256.Sum256([]byte(psid))
		fingerprint = fmt.Sprintf("sha256:%x", sum[:8])
	} else if cookies != "" {
		sum := sha256.Sum256([]byte(cookies))
		fingerprint = fmt.Sprintf("sha256:%x", sum[:8])
	}
	if fingerprint != "" {
		attributes = map[string]string{"cookie_fingerprint": fingerprint}
	}

	anonymous, _ := meta["anonymous"].(bool)
	authUser, _ := meta["auth_user"].(string)
	proxy, _ := meta["proxy"].(string)

	metadata := map[string]any{
		"type":           providerID,
		"email":          meta["email"],
		"label":          label,
		"disabled":       disabled,
		"anonymous":      anonymous,
		"auth_user":      authUser,
		"proxy":          proxy,
		"secure_1psid":   psid,
		"secure_1psidts": meta["secure_1psidts"],
		"cookies":        cookies,
	}

	return authParseResponse{
		Handled: true,
		Auth: authData{
			Provider:         providerID,
			FileName:         req.FileName,
			Label:            label,
			Disabled:         disabled,
			StorageJSON:      raw,
			Metadata:         metadata,
			Attributes:       attributes,
			NextRefreshAfter: time.Now().Add(24 * time.Hour).UTC(),
		},
	}
}

func refreshGeminiWebAuth(req authRefreshRequest) authRefreshResponse {
	meta := req.Metadata
	if meta == nil {
		_ = json.Unmarshal(req.StorageJSON, &meta)
	}
	if meta == nil {
		meta = map[string]any{"type": providerID}
	}

	label, _ := meta["label"].(string)
	disabled, _ := meta["disabled"].(bool)

	// Extract cookies from metadata
	cookieHeader := ""
	if cookies, ok := meta["cookies"].(string); ok && cookies != "" {
		cookieHeader = cookies
	} else if psid, ok := meta["secure_1psid"].(string); ok && psid != "" {
		parts := []string{fmt.Sprintf("__Secure-1PSID=%s", psid)}
		if psidts, ok := meta["secure_1psidts"].(string); ok && psidts != "" {
			parts = append(parts, fmt.Sprintf("__Secure-1PSIDTS=%s", psidts))
		}
		cookieHeader = strings.Join(parts, "; ")
	}

	nextRefresh := time.Now().Add(45 * time.Minute).UTC()
	rotated := false

	if cookieHeader != "" {
		// Create a lightweight client to rotate cookies
		cfg := defaultConfig()
		cfg.Cookies = cookieHeader
		if authUser, ok := meta["auth_user"].(string); ok {
			cfg.AuthUser = authUser
		}
		if proxy, ok := meta["proxy"].(string); ok {
			cfg.Proxy = proxy
		}

		client, err := NewClient(cfg, false)
		if err == nil {
			// Set base URLs from current config
			client.baseInitURL = EndpointInit
			client.baseBatchExecURL = EndpointBatchExec
			client.baseRotateURL = EndpointRotateCookies
			client.baseUploadURL = EndpointUpload

			ctx := context.Background()
			if err := client.Init(ctx); err == nil {
				if err := client.RotateCookies(); err == nil {
					// Rotation succeeded, update metadata with new cookies
					newCookieHeader := client.CookieHeader()
					if newCookieHeader != "" {
						meta["cookie"] = newCookieHeader
						meta["cookies"] = newCookieHeader
						meta["secure_1psid"] = client.cookies.Secure1PSID
						meta["secure_1psidts"] = client.cookies.Secure1PSIDTS
						meta["updated_at"] = time.Now().UTC().Format(time.RFC3339)
						rotated = true
					}
				}
			}
			client.Close()
		}
	}

	if !rotated {
		// Rotation failed or no cookies - schedule retry sooner
		nextRefresh = time.Now().Add(15 * time.Minute).UTC()
	}

	// Re-marshal StorageJSON with updated metadata
	updatedStorage, _ := json.Marshal(meta)

	auth := authData{
		Provider:         providerID,
		Label:            label,
		Disabled:         disabled,
		StorageJSON:      updatedStorage,
		Metadata:         meta,
		NextRefreshAfter: nextRefresh,
	}

	return authRefreshResponse{
		Auth:             auth,
		NextRefreshAfter: nextRefresh,
	}
}

func ensureAuthFile(configYAML []byte, cfg pluginConfig) {
	authDir := resolveAuthDir(configYAML)
	if authDir == "" {
		return
	}
	if info, err := os.Stat(authDir); err != nil || !info.IsDir() {
		return
	}

	entries, err := os.ReadDir(authDir)
	if err != nil {
		return
	}

	var emptyCandidate string
	hasGeminiWebAuth := false
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
			continue
		}
		filePath := filepath.Join(authDir, entry.Name())
		data, errRead := os.ReadFile(filePath)
		if errRead != nil {
			continue
		}
		if len(strings.TrimSpace(string(data))) == 0 {
			if strings.HasPrefix(strings.ToLower(entry.Name()), "gemini-web") {
				emptyCandidate = filePath
			}
			continue
		}
		var meta struct {
			Type string `json:"type"`
		}
		if errParse := json.Unmarshal(data, &meta); errParse == nil && strings.EqualFold(meta.Type, providerID) {
			hasGeminiWebAuth = true
		}
	}

	shouldCreate := false
	if !hasGeminiWebAuth {
		if cfg.Cookies != "" || cfg.Secure1PSID != "" || cfg.AllowAnonymous {
			shouldCreate = true
		}
	}

	if shouldCreate {
		targetPath := emptyCandidate
		if targetPath == "" {
			targetPath = filepath.Join(authDir, "gemini-web-default.json")
		}
		writeGeminiWebAuthFile(targetPath, cfg)
	}
}

func writeGeminiWebAuthFile(path string, cfg pluginConfig) bool {
	content := map[string]any{
		"type":           providerID,
		"email":          "gemini-web-user",
		"label":          "Gemini Web",
		"disabled":       false,
		"anonymous":      cfg.AllowAnonymous && cfg.Cookies == "" && cfg.Secure1PSID == "",
		"auth_user":      cfg.AuthUser,
		"proxy":          cfg.Proxy,
		"secure_1psid":   cfg.Secure1PSID,
		"secure_1psidts": cfg.Secure1PSIDTS,
		"cookies":        cfg.Cookies,
	}
	encoded, errMarshal := json.MarshalIndent(content, "", "  ")
	if errMarshal != nil {
		return false
	}
	if err := writeFileAtomic(path, encoded, 0o600); err != nil {
		return false
	}
	return true
}

func managementRegistration() managementRegistrationResponse {
	return managementRegistrationResponse{
		Routes: []managementRoute{
			{
				Method:      http.MethodGet,
				Path:        managementStatusPath,
				Description: "Gemini Web session status, cookie fingerprint, and available models",
			},
			{
				Method:      http.MethodGet,
				Path:        managementAccountsPath,
				Description: "Configured Gemini Web accounts with their status and models",
			},
			{
				Method:      http.MethodPost,
				Path:        managementCookiesPath,
				Description: "Add or update cookies for a Gemini Web account (validates against Google and persists)",
			},
			{
				Method:      http.MethodPost,
				Path:        managementRefreshPath,
				Description: "Rotate cookies and refresh session/models for a Gemini Web account",
			},
			{
				Method:      http.MethodGet,
				Path:        managementQuotaPath,
				Description: "Tier, policy, usage counters, and quota/cooldown status for Gemini Web accounts",
			},
		},
		Resources: []resourceRoute{{
			Path:        accountsResourcePath,
			Menu:        "Gemini Web accounts",
			Description: "Add, update cookies, rotate sessions, disable, and remove Gemini Web accounts.",
		}},
	}
}

func accountsPageResponse() managementResponse {
	return managementResponse{
		StatusCode: http.StatusOK,
		Headers: http.Header{
			"Content-Type":  []string{"text/html; charset=utf-8"},
			"Cache-Control": []string{"no-store"},
		},
		Body: bytes.Clone(accountsPageHTML),
	}
}

func jsonManagementResponse(status int, body any) managementResponse {
	raw, _ := json.Marshal(body)
	return managementResponse{
		StatusCode: status,
		Headers: http.Header{
			"Content-Type":  []string{"application/json"},
			"Cache-Control": []string{"no-store"},
		},
		Body: raw,
	}
}

func handleManagement(req managementRequest) managementResponse {
	path := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(req.Path), "/v0/management"), "/")
	// Resource pages are served without management auth: only the static page lives there.
	if page, ok := strings.CutPrefix(path, "/v0/resource/plugins/"+pluginID); ok {
		if page != accountsResourcePath {
			return jsonManagementResponse(http.StatusNotFound, map[string]string{"error": "unknown cliproxy-gemini-web resource"})
		}
		return accountsPageResponse()
	}

	method := strings.ToUpper(strings.TrimSpace(req.Method))
	switch {
	case method == http.MethodGet && path == "/gemini-web/status":
		return handleStatus(req)
	case method == http.MethodGet && path == "/gemini-web/accounts":
		return handleAccounts(req)
	case method == http.MethodPost && path == "/gemini-web/cookies":
		return handleUpdateCookies(req)
	case method == http.MethodPost && path == "/gemini-web/refresh":
		return handleRefreshAccount(req)
	case method == http.MethodGet && path == "/gemini-web/quota":
		return handleQuota(req)
	default:
		return jsonManagementResponse(http.StatusNotFound, map[string]string{"error": "unknown cliproxy-gemini-web management route"})
	}
}

func handleStatus(req managementRequest) managementResponse {
	authDir := currentAuthDir()
	clients := getAllClients()

	accounts := []map[string]any{}
	for key, client := range clients {
		info := client.GetSessionInfo()
		modelIDs := clientModelIDs(client)

		accounts = append(accounts, map[string]any{
			"key":                key,
			"healthy":            client.IsHealthy(),
			"anonymous":          client.anonymous,
			"cookie_fingerprint": info["cookie_fingerprint"],
			"models":             modelIDs,
			"model_count":        len(modelIDs),
			"updated_at":         time.Now().UTC().Format(time.RFC3339),
		})
	}

	return jsonManagementResponse(http.StatusOK, map[string]any{
		"provider":  providerID,
		"accounts":  accounts,
		"auth_dir":  authDir,
		"timestamp": time.Now().UTC().Format(time.RFC3339),
	})
}

func anonymousModelIDs() []string {
	for _, client := range getAllClients() {
		if client != nil && client.anonymous {
			if ids := clientModelIDs(client); len(ids) > 0 {
				return ids
			}
		}
	}
	ids := make([]string, len(advertisedAnonymousModels))
	copy(ids, advertisedAnonymousModels)
	return ids
}

func clientModelIDs(client *Client) []string {
	if client == nil {
		return []string{}
	}
	models := client.ListModels()
	ids := make([]string, len(models))
	for i, m := range models {
		ids[i] = m.ID
	}
	return ids
}

func getExistingClient(cfg pluginConfig, authMetadata map[string]any) *Client {
	accountCfg, err := withAccount(cfg, authMetadata)
	if err != nil {
		return nil
	}
	key := getClientKey(accountCfg, authMetadata)
	clientPoolMu.RLock()
	client := clientPool[key]
	clientPoolMu.RUnlock()
	return client
}

func putPooledClient(key string, client *Client) {
	var toClose []*Client
	clientPoolMu.Lock()
	if old, ok := clientPool[key]; ok && old != client {
		toClose = append(toClose, old)
	}
	clientPool[key] = client
	clientPoolLastUsed[key] = time.Now()
	toClose = append(toClose, evictOldestClientsLocked(maxClientPoolSize, key)...)
	clientPoolMu.Unlock()

	for _, c := range toClose {
		c.Close()
	}
}

func extractCookieHeader(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "{") {
		var obj map[string]any
		if err := json.Unmarshal([]byte(trimmed), &obj); err == nil && obj != nil {
			for k, v := range obj {
				lower := strings.ToLower(strings.TrimSpace(k))
				if lower == "cookie" || lower == "cookies" {
					if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
						trimmed = strings.TrimSpace(s)
						break
					}
				}
			}
		}
	}
	if len(trimmed) >= 7 && strings.EqualFold(trimmed[:7], "cookie:") {
		trimmed = strings.TrimSpace(trimmed[7:])
	}
	return trimmed
}

func sanitizeAccountSlug(raw string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-_")
}

func resolveAccountPath(authDir, account, email string, anonymous bool) (string, string, error) {
	account = strings.TrimSpace(account)
	email = strings.TrimSpace(email)

	var accountFile string
	switch {
	case account != "" && strings.HasSuffix(strings.ToLower(account), ".json"):
		if strings.Contains(account, "..") || strings.Contains(account, "/") || strings.Contains(account, "\\") {
			return "", "", fmt.Errorf("invalid account file name")
		}
		accountFile = account
	case account != "":
		slug := sanitizeAccountSlug(account)
		if slug == "" {
			return "", "", fmt.Errorf("invalid account name")
		}
		if !strings.HasPrefix(slug, "gemini-web-") {
			slug = "gemini-web-" + slug
		}
		accountFile = slug + ".json"
	case email != "":
		slug := sanitizeAccountSlug(email)
		if slug == "" {
			accountFile = "gemini-web-default.json"
		} else {
			if !strings.HasPrefix(slug, "gemini-web-") {
				slug = "gemini-web-" + slug
			}
			accountFile = slug + ".json"
		}
	case anonymous:
		accountFile = "gemini-web-anonymous.json"
	default:
		accountFile = "gemini-web-default.json"
	}

	if strings.Contains(accountFile, "..") || strings.Contains(accountFile, "/") || strings.Contains(accountFile, "\\") {
		return "", "", fmt.Errorf("invalid account file name")
	}

	accountPath := filepath.Join(authDir, accountFile)
	absAuthDir, err := filepath.Abs(authDir)
	if err != nil {
		return "", "", fmt.Errorf("invalid auth_dir path")
	}
	absAccountPath, err := filepath.Abs(accountPath)
	if err != nil {
		return "", "", fmt.Errorf("invalid account file path")
	}
	rel, err := filepath.Rel(absAuthDir, absAccountPath)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) || strings.ContainsAny(rel, "/\\") {
		return "", "", fmt.Errorf("invalid account file path")
	}

	return accountFile, accountPath, nil
}

func computeAccountFingerprint(meta map[string]any) string {
	psid, _ := meta["secure_1psid"].(string)
	cookies, _ := meta["cookies"].(string)
	if psid != "" {
		sum := sha256.Sum256([]byte(psid))
		return fmt.Sprintf("sha256:%x", sum[:8])
	}
	if cookies != "" {
		sum := sha256.Sum256([]byte(cookies))
		return fmt.Sprintf("sha256:%x", sum[:8])
	}
	return ""
}

func handleAccounts(req managementRequest) managementResponse {
	authDir := currentAuthDir()
	if authDir == "" {
		return jsonManagementResponse(http.StatusOK, map[string]any{
			"provider": providerID,
			"accounts": []map[string]any{},
			"auth_dir": "",
		})
	}

	entries, err := os.ReadDir(authDir)
	if err != nil {
		return jsonManagementResponse(http.StatusInternalServerError, map[string]string{"error": err.Error()})
	}

	cfg := currentConfig()
	type accountRecord struct {
		file        string
		email       string
		label       string
		disabled    bool
		anonymous   bool
		authUser    string
		updatedAt   string
		hasCookies  bool
		fingerprint string
		meta        map[string]any
		client      *Client
		usagePools  []GeminiUsagePool
		errMsg      string
	}

	var records []*accountRecord
	var toProbe []*accountRecord

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(authDir, entry.Name()))
		if err != nil {
			continue
		}
		var meta map[string]any
		if json.Unmarshal(data, &meta) != nil || meta == nil {
			continue
		}
		if typ, _ := meta["type"].(string); !strings.EqualFold(typ, providerID) {
			continue
		}

		email, _ := meta["email"].(string)
		label, _ := meta["label"].(string)
		disabled, _ := meta["disabled"].(bool)
		anonymous, _ := meta["anonymous"].(bool)
		authUser, _ := meta["auth_user"].(string)
		updatedAt, _ := meta["updated_at"].(string)
		if updatedAt == "" {
			if info, errInfo := entry.Info(); errInfo == nil {
				updatedAt = info.ModTime().UTC().Format(time.RFC3339)
			}
		}

		psid, _ := meta["secure_1psid"].(string)
		cookies, _ := meta["cookies"].(string)
		hasCookies := psid != "" || cookies != ""
		fingerprint := computeAccountFingerprint(meta)

		rec := &accountRecord{
			file:        entry.Name(),
			email:       email,
			label:       label,
			disabled:    disabled,
			anonymous:   anonymous,
			authUser:    authUser,
			updatedAt:   updatedAt,
			hasCookies:  hasCookies,
			fingerprint: fingerprint,
			meta:        meta,
		}
		if !anonymous {
			rec.client = getExistingClient(cfg, meta)
			if !disabled && hasCookies {
				toProbe = append(toProbe, rec)
			} else if !disabled && !hasCookies {
				rec.errMsg = "No cookies configured"
			}
		}
		records = append(records, rec)
	}

	if len(toProbe) > 0 {
		var wg sync.WaitGroup
		for _, rec := range toProbe {
			wg.Add(1)
			go func(r *accountRecord) {
				defer wg.Done()
				if r.client == nil || !r.client.IsHealthy() {
					c, err := getOrCreateClient(cfg, r.meta)
					if err != nil {
						r.errMsg = err.Error()
						return
					}
					r.client = c
					if c != nil && !c.IsHealthy() {
						ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
						initErr := c.Init(ctx)
						cancel()
						if initErr != nil {
							r.errMsg = initErr.Error()
							return
						}
					}
				}
				if r.client != nil && r.client.IsHealthy() {
					uCtx, uCancel := context.WithTimeout(context.Background(), 6*time.Second)
					if uInfo, _ := r.client.FetchUsageInfo(uCtx); uInfo != nil {
						r.usagePools = uInfo.Pools
					}
					uCancel()
				}
			}(rec)
		}
		wg.Wait()
	}

	accounts := make([]map[string]any, 0, len(records))
	for _, rec := range records {
		healthy := false
		models := []string{}
		if rec.anonymous {
			healthy = !rec.disabled
			models = anonymousModelIDs()
		} else if rec.client != nil {
			healthy = rec.client.IsHealthy()
			models = clientModelIDs(rec.client)
		}

		accountCfg, _ := withAccount(cfg, rec.meta)
		clientKey := getClientKey(accountCfg, rec.meta)
		qSnap := getQuotaSnapshot(clientKey, rec.client, rec.anonymous)

		accounts = append(accounts, map[string]any{
			"file":               rec.file,
			"email":              rec.email,
			"label":              rec.label,
			"auth_user":          rec.authUser,
			"disabled":           rec.disabled,
			"anonymous":          rec.anonymous,
			"has_cookies":        rec.hasCookies,
			"cookie_fingerprint": rec.fingerprint,
			"healthy":            healthy,
			"models":             models,
			"model_count":        len(models),
			"updated_at":         rec.updatedAt,
			"error":              rec.errMsg,
			"tier":               qSnap.Tier,
			"policy":             qSnap.Policy,
			"rate_limited":       qSnap.RateLimited,
			"rate_limited_until": qSnap.RateLimitedUntil,
			"downgraded_models":  qSnap.DowngradedModels,
			"usage_pools":        rec.usagePools,
		})
	}

	return jsonManagementResponse(http.StatusOK, map[string]any{
		"provider": providerID,
		"accounts": accounts,
		"auth_dir": authDir,
	})
}

func handleUpdateCookies(req managementRequest) managementResponse {
	var payload struct {
		Cookies   string `json:"cookies"`
		Account   string `json:"account"`
		Email     string `json:"email"`
		AuthUser  string `json:"auth_user"`
		Anonymous bool   `json:"anonymous"`
	}
	if err := json.Unmarshal(req.Body, &payload); err != nil {
		return jsonManagementResponse(http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
	}

	cookies := extractCookieHeader(payload.Cookies)
	if !payload.Anonymous && cookies == "" {
		return jsonManagementResponse(http.StatusBadRequest, map[string]string{"error": "cookies field is required"})
	}

	authDir := currentAuthDir()
	if authDir == "" {
		return jsonManagementResponse(http.StatusInternalServerError, map[string]string{"error": "auth_dir not configured"})
	}

	accountFile, accountPath, err := resolveAccountPath(authDir, payload.Account, payload.Email, payload.Anonymous)
	if err != nil {
		return jsonManagementResponse(http.StatusBadRequest, map[string]string{"error": err.Error()})
	}

	var existingMeta map[string]any
	if data, errRead := os.ReadFile(accountPath); errRead == nil {
		_ = json.Unmarshal(data, &existingMeta)
	}
	if existingMeta == nil {
		existingMeta = map[string]any{
			"type":     providerID,
			"disabled": false,
		}
	}

	email := strings.TrimSpace(payload.Email)
	if email != "" {
		existingMeta["email"] = email
	}
	if lbl, _ := existingMeta["label"].(string); strings.TrimSpace(lbl) == "" {
		switch {
		case email != "":
			existingMeta["label"] = email
		case payload.Account != "" && !strings.HasSuffix(strings.ToLower(strings.TrimSpace(payload.Account)), ".json"):
			existingMeta["label"] = strings.TrimSpace(payload.Account)
		case payload.Anonymous:
			existingMeta["label"] = "Gemini Web (Anonymous)"
		default:
			existingMeta["label"] = "Gemini Web"
		}
	}
	if strings.TrimSpace(payload.AuthUser) != "" {
		existingMeta["auth_user"] = strings.TrimSpace(payload.AuthUser)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	existingMeta["updated_at"] = now

	if payload.Anonymous {
		existingMeta["anonymous"] = true
		existingMeta["cookies"] = ""
		existingMeta["secure_1psid"] = ""
		existingMeta["secure_1psidts"] = ""

		if err := os.MkdirAll(authDir, 0o700); err != nil {
			return jsonManagementResponse(http.StatusInternalServerError, map[string]string{"error": "failed to create auth_dir: " + err.Error()})
		}
		encoded, _ := json.MarshalIndent(existingMeta, "", "  ")
		if err := writeFileAtomic(accountPath, encoded, 0o600); err != nil {
			return jsonManagementResponse(http.StatusInternalServerError, map[string]string{"error": "failed to write auth file: " + err.Error()})
		}
		invalidateModelsCacheOnly()
		models := anonymousModelIDs()
		return jsonManagementResponse(http.StatusOK, map[string]any{
			"success":     true,
			"message":     "Anonymous account saved successfully",
			"file":        accountFile,
			"anonymous":   true,
			"models":      models,
			"model_count": len(models),
			"updated_at":  now,
		})
	}

	existingMeta["cookies"] = cookies
	existingMeta["secure_1psid"] = ""
	existingMeta["secure_1psidts"] = ""
	for _, part := range strings.Split(cookies, ";") {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(part, "__Secure-1PSID=") {
			existingMeta["secure_1psid"] = strings.TrimPrefix(part, "__Secure-1PSID=")
		} else if strings.HasPrefix(part, "__Secure-1PSIDTS=") {
			existingMeta["secure_1psidts"] = strings.TrimPrefix(part, "__Secure-1PSIDTS=")
		}
	}
	existingMeta["anonymous"] = false

	cfg := currentConfig()
	valCfg, err := withAccount(cfg, existingMeta)
	if err != nil {
		return jsonManagementResponse(http.StatusBadGateway, map[string]string{"error": "failed to apply auth metadata: " + err.Error()})
	}
	tempClient, err := NewClient(valCfg, false)
	if err != nil {
		return jsonManagementResponse(http.StatusBadGateway, map[string]string{"error": "failed to create client: " + err.Error()})
	}

	ctx := context.Background()
	if err := tempClient.UpdateCookies(ctx, cookies); err != nil {
		tempClient.Close()
		return jsonManagementResponse(http.StatusBadGateway, map[string]string{"error": "cookie validation failed: " + err.Error()})
	}

	if updated := tempClient.GetCookies(); updated != nil && updated.Secure1PSIDTS != "" {
		existingMeta["secure_1psidts"] = updated.Secure1PSIDTS
	}

	tempClient.ensureAutoRefresh()
	putPooledClient(getClientKey(valCfg, existingMeta), tempClient)

	if err := os.MkdirAll(authDir, 0o700); err != nil {
		return jsonManagementResponse(http.StatusInternalServerError, map[string]string{"error": "failed to create auth_dir: " + err.Error()})
	}
	encoded, _ := json.MarshalIndent(existingMeta, "", "  ")
	if err := writeFileAtomic(accountPath, encoded, 0o600); err != nil {
		return jsonManagementResponse(http.StatusInternalServerError, map[string]string{"error": "failed to write auth file: " + err.Error()})
	}

	reconcileAccounts()
	invalidateModelsCacheOnly()
	modelIDs := clientModelIDs(tempClient)
	return jsonManagementResponse(http.StatusOK, map[string]any{
		"success":            true,
		"message":            "Cookies updated and validated successfully",
		"file":               accountFile,
		"cookie_fingerprint": computeAccountFingerprint(existingMeta),
		"models":             modelIDs,
		"model_count":        len(modelIDs),
		"updated_at":         now,
	})
}

func handleRefreshAccount(req managementRequest) managementResponse {
	var payload struct {
		Account string `json:"account"`
	}
	if err := json.Unmarshal(req.Body, &payload); err != nil {
		return jsonManagementResponse(http.StatusBadRequest, map[string]string{"error": "invalid JSON: " + err.Error()})
	}
	account := strings.TrimSpace(payload.Account)
	if account == "" {
		return jsonManagementResponse(http.StatusBadRequest, map[string]string{"error": "account field is required"})
	}

	authDir := currentAuthDir()
	if authDir == "" {
		return jsonManagementResponse(http.StatusInternalServerError, map[string]string{"error": "auth_dir not configured"})
	}

	accountFile, accountPath, err := resolveAccountPath(authDir, account, "", false)
	if err != nil {
		return jsonManagementResponse(http.StatusBadRequest, map[string]string{"error": err.Error()})
	}

	data, err := os.ReadFile(accountPath)
	if err != nil {
		if os.IsNotExist(err) {
			return jsonManagementResponse(http.StatusNotFound, map[string]string{"error": "account not found"})
		}
		return jsonManagementResponse(http.StatusInternalServerError, map[string]string{"error": "failed to read auth file: " + err.Error()})
	}

	var meta map[string]any
	if err := json.Unmarshal(data, &meta); err != nil || meta == nil {
		return jsonManagementResponse(http.StatusBadRequest, map[string]string{"error": "invalid account file JSON"})
	}
	if typ, _ := meta["type"].(string); !strings.EqualFold(typ, providerID) {
		return jsonManagementResponse(http.StatusBadRequest, map[string]string{"error": "not a gemini-web account"})
	}

	now := time.Now().UTC().Format(time.RFC3339)
	disabled, _ := meta["disabled"].(bool)
	if anonymous, _ := meta["anonymous"].(bool); anonymous {
		models := anonymousModelIDs()
		return jsonManagementResponse(http.StatusOK, map[string]any{
			"success":     true,
			"file":        accountFile,
			"anonymous":   true,
			"healthy":     !disabled,
			"models":      models,
			"model_count": len(models),
			"updated_at":  now,
		})
	}

	cfg := currentConfig()
	client, err := getOrCreateClient(cfg, meta)
	if err != nil {
		return jsonManagementResponse(http.StatusBadGateway, map[string]string{"error": "failed to create client: " + err.Error()})
	}

	rotateErr := client.RotateCookiesSafe()
	ctx := context.Background()
	if err := client.Init(ctx); err != nil {
		client.mu.Lock()
		client.healthy = false
		client.mu.Unlock()
		return jsonManagementResponse(http.StatusBadGateway, map[string]string{"error": "session refresh failed: " + err.Error()})
	}

	if updated := client.GetCookies(); updated != nil && updated.Secure1PSIDTS != "" {
		meta["secure_1psidts"] = updated.Secure1PSIDTS
	}
	if liveCookies := strings.TrimSpace(client.CookieHeader()); liveCookies != "" {
		meta["cookies"] = liveCookies
	}
	meta["updated_at"] = now
	if encoded, errMarshal := json.MarshalIndent(meta, "", "  "); errMarshal == nil {
		_ = writeFileAtomic(accountPath, encoded, 0o600)
	}

	invalidateModelsCacheOnly()
	modelIDs := clientModelIDs(client)
	return jsonManagementResponse(http.StatusOK, map[string]any{
		"success":            true,
		"file":               accountFile,
		"healthy":            client.IsHealthy(),
		"rotated":            rotateErr == nil,
		"cookie_fingerprint": computeAccountFingerprint(meta),
		"models":             modelIDs,
		"model_count":        len(modelIDs),
		"updated_at":         now,
	})
}

func handleQuota(req managementRequest) managementResponse {
	authDir := currentAuthDir()
	cfg := currentConfig()
	accounts := []map[string]any{}

	if authDir != "" {
		if entries, err := os.ReadDir(authDir); err == nil {
			for _, entry := range entries {
				if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
					continue
				}
				data, err := os.ReadFile(filepath.Join(authDir, entry.Name()))
				if err != nil {
					continue
				}
				var meta map[string]any
				if json.Unmarshal(data, &meta) != nil || meta == nil {
					continue
				}
				if typ, _ := meta["type"].(string); !strings.EqualFold(typ, providerID) {
					continue
				}

				email, _ := meta["email"].(string)
				label, _ := meta["label"].(string)
				disabled, _ := meta["disabled"].(bool)
				anonymous, _ := meta["anonymous"].(bool)

				var client *Client
				if !anonymous {
					client = getExistingClient(cfg, meta)
				}
				accountCfg, _ := withAccount(cfg, meta)
				clientKey := getClientKey(accountCfg, meta)
				qSnap := getQuotaSnapshot(clientKey, client, anonymous)

				accounts = append(accounts, map[string]any{
					"file":               entry.Name(),
					"email":              email,
					"label":              label,
					"disabled":           disabled,
					"anonymous":          anonymous,
					"tier":               qSnap.Tier,
					"policy":             qSnap.Policy,
					"rate_limited":       qSnap.RateLimited,
					"rate_limited_until": qSnap.RateLimitedUntil,
					"downgraded_models":  qSnap.DowngradedModels,
					"quota":              buildQuotaForClient(context.Background(), clientKey, client),
				})
			}
		}
	}

	return jsonManagementResponse(http.StatusOK, map[string]any{
		"provider":  providerID,
		"accounts":  accounts,
		"timestamp": time.Now().UTC().Format(time.RFC3339),
	})
}

func invalidateModelsCacheOnly() {
	modelsCacheMu.Lock()
	modelsCache = nil
	modelsCacheTime = time.Time{}
	modelsCacheMu.Unlock()
}

var (
	modelsCache     []ModelInfo
	modelsCacheMu   sync.RWMutex
	modelsCacheTime time.Time
	modelsCacheTTL  = 5 * time.Minute
)

func cachedEnabledModels(cfg pluginConfig) []ModelInfo {
	modelsCacheMu.RLock()
	if time.Since(modelsCacheTime) < modelsCacheTTL && len(modelsCache) > 0 {
		defer modelsCacheMu.RUnlock()
		return cloneModels(modelsCache)
	}
	modelsCacheMu.RUnlock()

	modelsCacheMu.Lock()
	defer modelsCacheMu.Unlock()
	if time.Since(modelsCacheTime) < modelsCacheTTL && len(modelsCache) > 0 {
		return cloneModels(modelsCache)
	}

	clients := getAllClients()
	var allModels []ModelInfo
	seenModelIDs := make(map[string]bool)
	hasAnonymousDiscovered := false
	for _, client := range clients {
		models := client.ListModels()
		if client.anonymous && len(models) > 0 {
			hasAnonymousDiscovered = true
		}
		for _, m := range models {
			modelID := providerID + "/" + m.ID
			if seenModelIDs[modelID] {
				continue
			}
			allModels = append(allModels, toPublicModelInfo(m))
			seenModelIDs[modelID] = true
		}
	}

	if cfg.AllowAnonymous && !hasAnonymousDiscovered {
		for _, name := range advertisedAnonymousModels {
			modelID := providerID + "/" + name
			if seenModelIDs[modelID] {
				continue
			}
			allModels = append(allModels, ModelInfo{
				ID:                         modelID,
				Object:                     "model",
				OwnedBy:                    "google",
				DisplayName:                name,
				Name:                       name,
				Description:                name,
				SupportedGenerationMethods: []string{"chat-completions"},
				UserDefined:                false,
				Thinking: struct {
					Levels []string `json:"Levels"`
				}{Levels: []string{}},
			})
			seenModelIDs[modelID] = true
		}
	}

	modelsCache = allModels
	modelsCacheTime = time.Now()
	return cloneModels(modelsCache)
}

func cloneModels(src []ModelInfo) []ModelInfo {
	dst := make([]ModelInfo, len(src))
	copy(dst, src)
	return dst
}

func invalidateModels() {
	modelsCacheMu.Lock()
	modelsCache = nil
	modelsCacheTime = time.Time{}
	modelsCacheMu.Unlock()

	clientPoolMu.Lock()
	defer clientPoolMu.Unlock()
	for _, client := range clientPool {
		client.mu.Lock()
		client.cachedModels = nil
		client.healthy = false
		client.mu.Unlock()
	}
}

func pluginRegistration() registration {
	return registration{
		SchemaVersion: schemaVersion,
		Metadata: metadata{
			Name:             "CLIProxy Gemini Web",
			Version:          pluginVersion,
			Author:           "ddevr",
			GitHubRepository: "https://github.com/ddevr/cliproxy-gemini-web",
			ConfigFields: []configField{
				{Name: "cookies", Type: "string", Default: "", Description: "Full browser Cookie header from gemini.google.com (includes all session cookies)."},
				{Name: "secure_1psid", Type: "string", Default: "", Description: "Optional __Secure-1PSID cookie value (used if full cookies header is not set)."},
				{Name: "secure_1psidts", Type: "string", Default: "", Description: "Optional __Secure-1PSIDTS cookie value."},
				{Name: "auth_user", Type: "string", Default: "", Description: "Google multi-login account slot (e.g., \"2\" for /u/2/)."},
				{Name: "allow_anonymous", Type: "boolean", Default: false, Description: "Allow unauthenticated Gemini Web requests using static MODE_CATEGORY models."},
				{Name: "temporary_chats", Type: "boolean", Default: false, Description: "Use stateless/incognito Gemini Web chats (inner[45] = 1)."},
				{Name: "save_history", Type: "boolean", Default: true, Description: "Persist Gemini Web chat history (setting false behaves like temporary_chats: true)."},
				{Name: "refresh_interval_minutes", Type: "integer", Default: 45, Description: "Cookie rotation interval in minutes (minimum 10)."},
				{Name: "max_retries", Type: "integer", Default: 3, Description: "Max retry attempts on transient errors, stream stalls, or canned error replies."},
				{Name: "first_response_timeout", Type: "string", Default: "180s", Description: "Timeout before answer starts (0s disables)."},
				{Name: "stream_idle_timeout", Type: "string", Default: "60s", Description: "Timeout after answer starts (0s disables)."},
				{Name: "request_timeout", Type: "string", Default: "5m", Description: "Overall HTTP request timeout."},
				{Name: "proxy", Type: "string", Default: "", Description: "Optional HTTP/HTTPS proxy URL (falls back to environment proxy)."},
				{Name: "default_model", Type: "string", Default: "gemini-auto", Description: "Fallback model ID."},
				{Name: "reasoning_effort", Type: "enum", Default: "", EnumValues: []string{"low", "medium", "high"}, Description: "Default thinking level (low, medium, high). Empty uses per-model default."},
				{Name: "gemini_bl", Type: "string", Default: "boq_gemini-web-uiserver_20261207.02_p0", Description: "Fallback build label for anonymous mode."},
				{Name: "auto_delete_expired_sessions", Type: "boolean", Default: false, Description: "Automatically delete expired/evicted Gemini Web conversations in the background using GzXR5e."},
				{Name: "cookie_cache_dir", Type: "string", Default: "", Description: "Optional directory to cache rotated __Secure-1PSIDTS files."},
				{Name: "error_replies", Type: "string", Default: "", Description: "Additional canned error replies to retry (one per line, YAML list format)."},
				{Name: "max_prompt_bytes", Type: "integer", Default: 180000, Description: "Maximum prompt size in bytes before applying max_prompt_action (0 disables)."},
				{Name: "max_prompt_action", Type: "enum", Default: "stage", EnumValues: []string{"stage", "trim", "error"}, Description: "Action when prompt exceeds max_prompt_bytes: stage as prompt_context.txt attachment, trim middle messages, or return HTTP 413 error."},
				{Name: "stream_keepalive_interval", Type: "string", Default: "15s", Description: "SSE comment keepalive interval while buffering streamed tool/protocol responses (0s disables, minimum 5s)."},
				{Name: "session_idle_ttl", Type: "string", Default: "6h", Description: "Idle TTL for tool-using agent sessions in the auto-session cache."},
				{Name: "session_oneshot_ttl", Type: "string", Default: "30m", Description: "Idle TTL for non-tool one-shot sessions in the auto-session cache."},
				{Name: "session_cache_size", Type: "integer", Default: 512, Description: "Maximum number of cached auto-sessions (minimum 16)."},
			},
		},
		Capabilities: registrationCapability{
			Scheduler:                 false,
			SchedulerAcrossPriorities: false,
			RequestInterceptor:        false,
			ModelRegistrar:            true,
			ModelProvider:             true,
			ModelRouter:               true,
			Executor:                  true,
			ExecutorModelScope:        "oauth",
			ExecutorInputFormats:      []string{"chat-completions", "responses", "openai-response", "anthropic", "gemini"},
			ExecutorOutputFormats:     []string{"chat-completions", "responses", "openai-response", "anthropic", "gemini"},
			ManagementAPI:             true,
			QuotaProvider:             true,
			AuthProvider:              true,
			RequestLifecyclePlugin:    true,
			CommandLinePlugin:         true,
		},
	}
}
