package main

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	EndpointInit          = "https://gemini.google.com/app"
	EndpointGenerate      = "https://gemini.google.com/_/BardChatUi/data/assistant.lamda.BardFrontendService/StreamGenerate"
	EndpointBatchExec     = "https://gemini.google.com/_/BardChatUi/data/batchexecute"
	EndpointRotateCookies = "https://accounts.google.com/RotateCookies"
	EndpointUpload        = "https://content-push.googleapis.com/upload"

	uploadTimeout = 2 * time.Minute

	defaultRefreshIntervalMinutes = 15
	minRefreshIntervalMinutes     = 10

	defaultPushID = "feeds/mcudyrk2a4khkz"

	cookieSourceEnv      = "env"
	cookieSourceRotation = "rotation"
	cookieSourceAdmin    = "admin-api"
)

var (
	defaultErrorReplies = []string{
		"I seem to be encountering an error. Can I try something else for you?",
		"I encountered an error doing what you asked. Could you try again?",
		"I'm having a hard time fulfilling your request. Can I help you with something else instead?",
		"Something went wrong. Please try again.",
		"Sorry, something went wrong. Please try your request again.",
		"Something went wrong.",
	}
)

type CookieStore struct {
	Secure1PSID   string    `json:"__Secure-1PSID"`
	Secure1PSIDTS string    `json:"__Secure-1PSIDTS"`
	UpdatedAt     time.Time `json:"updated_at"`
	Source        string    `json:"source,omitempty"`
	mu            sync.RWMutex
}

func (c *CookieStore) ToHTTPCookies() []*http.Cookie {
	c.mu.RLock()
	defer c.mu.RUnlock()
	var cookies []*http.Cookie
	if c.Secure1PSID != "" {
		cookies = append(cookies, &http.Cookie{Name: "__Secure-1PSID", Value: c.Secure1PSID, Domain: ".google.com", Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteNoneMode})
	}
	if c.Secure1PSIDTS != "" {
		cookies = append(cookies, &http.Cookie{Name: "__Secure-1PSIDTS", Value: c.Secure1PSIDTS, Domain: ".google.com", Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteNoneMode})
	}
	return cookies
}

func (c *CookieStore) CookieHeader() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	parts := []string{}
	if c.Secure1PSID != "" {
		parts = append(parts, fmt.Sprintf("__Secure-1PSID=%s", c.Secure1PSID))
	}
	if c.Secure1PSIDTS != "" {
		parts = append(parts, fmt.Sprintf("__Secure-1PSIDTS=%s", c.Secure1PSIDTS))
	}
	return strings.Join(parts, "; ")
}

// CookieHeader returns the current cookie header in a thread-safe manner.
func (c *Client) CookieHeader() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cookieHeader
}

type Client struct {
	httpClient             *http.Client
	cookies                *CookieStore
	configuredCookieHeader string
	authUser               string
	at                     string
	cookieHeader           string
	pushID                 string
	buildLabel             string
	sessionID              string
	language               string
	generationID           string
	mu                     sync.RWMutex
	healthy                bool
	anonymous              bool
	tierName               string
	policy                 string
	lastUsageInfo          *GeminiUsageInfo
	lastUsageAt            time.Time

	autoRefresh          bool
	refreshInterval      time.Duration
	stopRefresh          chan struct{}
	maxRetries           int
	cachedModels         []geminiModel
	defaultTemporary     bool
	firstResponseTimeout time.Duration
	streamIdleTimeout    time.Duration
	errorReplies         []string

	refreshSessionTokenFn func(ctx context.Context) error
	rotateFn              func() error
	sessionValidator      func(ctx context.Context, cookieHeader string) error
	sessionMu             sync.Mutex
	refreshOnce           sync.Once
	anonInitOnce          sync.Once
	envCookieHash         string
	cookieCacheDir        string
	lastSavedSession      string
	sessionFileMu         sync.Mutex
	closeOnce             sync.Once

	baseInitURL      string
	baseGenerateURL  string
	baseBatchExecURL string
	baseRotateURL    string
	baseUploadURL    string
}

func NewClient(cfg pluginConfig, anonymous bool) (*Client, error) {
	jar, _ := cookiejar.New(nil)
	psid := cfg.Secure1PSID
	psidts := cfg.Secure1PSIDTS
	if cfg.Cookies != "" {
		if psid == "" {
			psid = cookieHeaderValue(cfg.Cookies, "__Secure-1PSID")
		}
		if psidts == "" {
			psidts = cookieHeaderValue(cfg.Cookies, "__Secure-1PSIDTS")
		}
	}
	cookies := &CookieStore{
		Secure1PSID:   psid,
		Secure1PSIDTS: psidts,
		UpdatedAt:     time.Now(),
		Source:        cookieSourceEnv,
	}

	refreshInterval := time.Duration(cfg.RefreshIntervalMinutes) * time.Minute
	if refreshInterval <= 0 {
		refreshInterval = defaultRefreshIntervalMinutes * time.Minute
	}

	cookieCacheDir := cfg.CookieCacheDir
	if !anonymous && cookieCacheDir == "" {
		if cfgDir, err := os.UserConfigDir(); err == nil && cfgDir != "" {
			cookieCacheDir = filepath.Join(cfgDir, "cliproxy-gemini-web", "cache")
		} else if home, err := os.UserHomeDir(); err == nil && home != "" {
			cookieCacheDir = filepath.Join(home, ".config", "cliproxy-gemini-web", "cache")
		}
	}

	client := &Client{
		httpClient:             makeHTTPClient(cfg, jar),
		cookies:                cookies,
		configuredCookieHeader: strings.TrimSpace(cfg.Cookies),
		authUser:               strings.TrimSpace(cfg.AuthUser),
		autoRefresh:            true,
		refreshInterval:        refreshInterval,
		stopRefresh:            make(chan struct{}),
		maxRetries:             cfg.MaxRetries,
		defaultTemporary:       cfg.TemporaryChats,
		firstResponseTimeout:   parseDuration(cfg.FirstResponseTimeout),
		streamIdleTimeout:      parseDuration(cfg.StreamIdleTimeout),
		errorReplies:           append(append([]string(nil), defaultErrorReplies...), cfg.ErrorReplies...),
		anonymous:              anonymous,
		cookieCacheDir:         cookieCacheDir,
		baseInitURL:            EndpointInit,
		baseGenerateURL:        EndpointGenerate,
		baseBatchExecURL:       EndpointBatchExec,
		baseRotateURL:          EndpointRotateCookies,
		baseUploadURL:          EndpointUpload,
	}

	if cfg.GeminiBL != "" {
		client.buildLabel = cfg.GeminiBL
	}

	if anonymous {
		client.tierName = "Anonymous"
	} else {
		cookieStr := cfg.Cookies
		if cookieStr == "" && cfg.Secure1PSID != "" {
			parts := []string{fmt.Sprintf("__Secure-1PSID=%s", cfg.Secure1PSID)}
			if cfg.Secure1PSIDTS != "" {
				parts = append(parts, fmt.Sprintf("__Secure-1PSIDTS=%s", cfg.Secure1PSIDTS))
			}
			cookieStr = strings.Join(parts, "; ")
		}
		client.envCookieHash = cookieHeaderHash(cookieStr)
	}

	return client, nil
}

func parseDuration(s string) time.Duration {
	d, _ := time.ParseDuration(s)
	return d
}

func cookieHeaderHash(header string) string {
	sum := sha256.Sum256([]byte(header))
	return hex.EncodeToString(sum[:])
}

func (c *Client) Init(ctx context.Context) error {
	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()

	if c.anonymous {
		if err := c.refreshSessionTokenCompat(ctx); err != nil {
			return err
		}
		return nil
	}

	if pushed, ok := c.loadPushedSession(); ok {
		c.usePushedSession(pushed)
	}

	c.cookies.mu.Lock()
	c.cookies.Secure1PSID = cleanCookie(c.cookies.Secure1PSID)
	configPSIDTS := cleanCookie(c.cookies.Secure1PSIDTS)
	c.cookies.Secure1PSIDTS = configPSIDTS
	psid := c.cookies.Secure1PSID
	c.cookies.mu.Unlock()

	if psid != "" && configPSIDTS == "" {
		if cachedTS, err := c.LoadCachedCookies(); err == nil && cachedTS != "" {
			c.cookies.mu.Lock()
			c.cookies.Secure1PSIDTS = cachedTS
			configPSIDTS = cachedTS
			c.cookies.mu.Unlock()
		}
	}

	if psid != "" && configPSIDTS == "" {
		if err := c.RotateCookies(); err != nil {
			// Log but continue
		}
	}

	// Initialize jar with all cookies from configured cookie header (if any)
	// This ensures all cookies (SAPISID, APISID, NID, __Secure-3PSID, OSID, __Secure-OSID, etc.) are in the jar
	c.mu.RLock()
	configuredCookieHeader := c.configuredCookieHeader
	c.mu.RUnlock()
	if configuredCookieHeader != "" {
		c.syncJarFromHeader(configuredCookieHeader)
	} else {
		googleURL, _ := url.Parse("https://google.com")
		c.httpClient.Jar.SetCookies(googleURL, c.cookies.ToHTTPCookies())
	}

	configErr := c.refreshSessionTokenCompat(ctx)
	err := configErr
	if err != nil {
		if cachedTS, cerr := c.LoadCachedCookies(); cerr == nil && cachedTS != "" && cachedTS != configPSIDTS {
			c.cookies.mu.Lock()
			c.cookies.Secure1PSIDTS = cachedTS
			c.cookies.mu.Unlock()
			googleURL, _ := url.Parse("https://google.com")
			c.httpClient.Jar.SetCookies(googleURL, c.cookies.ToHTTPCookies())
			err = c.refreshSessionTokenCompat(ctx)
			if err == nil {
				// Success with cached
			}
		}
		if err != nil {
			if rotErr := c.rotateCompat(); rotErr == nil {
				err = c.refreshSessionTokenCompat(ctx)
			}
		}
	}

	if err != nil {
		return configErr
	}

	c.mu.RLock()
	liveHeader := c.cookieHeader
	c.mu.RUnlock()
	if liveHeader != "" {
		c.syncJarFromHeader(liveHeader)
	}
	c.syncCookiePair(liveHeader)
	_ = c.SaveCachedCookies()
	c.saveLiveSession()

	c.ensureAutoRefresh()
	return nil
}


func (c *Client) syncJarFromHeader(header string) {
	if c.httpClient == nil || c.httpClient.Jar == nil || strings.TrimSpace(header) == "" {
		return
	}
	googleURL, _ := url.Parse("https://google.com")
	geminiURL, _ := url.Parse("https://gemini.google.com")
	var googleCookies []*http.Cookie
	var geminiCookies []*http.Cookie
	for _, part := range strings.Split(header, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		idx := strings.Index(part, "=")
		if idx <= 0 {
			continue
		}
		name := strings.TrimSpace(part[:idx])
		value := strings.TrimSpace(part[idx+1:])
		if name == "" {
			continue
		}
		if name == "OSID" || name == "__Secure-OSID" || strings.HasPrefix(name, "__Host-") {
			geminiCookies = append(geminiCookies, &http.Cookie{
				Name:     name,
				Value:    value,
				Path:     "/",
				Secure:   true,
				HttpOnly: true,
				SameSite: http.SameSiteNoneMode,
			})
			continue
		}
		googleCookies = append(googleCookies, &http.Cookie{
			Name:     name,
			Value:    value,
			Domain:   ".google.com",
			Path:     "/",
			Secure:   true,
			HttpOnly: true,
			SameSite: http.SameSiteNoneMode,
		})
	}
	if len(googleCookies) > 0 {
		c.httpClient.Jar.SetCookies(googleURL, googleCookies)
	}
	if len(geminiCookies) > 0 {
		c.httpClient.Jar.SetCookies(geminiURL, geminiCookies)
	}
}

func (c *Client) ensureAnonymousInit(ctx context.Context) {
	if !c.anonymous {
		return
	}
	c.mu.RLock()
	initialized := c.healthy && c.buildLabel != "" && len(c.cachedModels) > 0
	c.mu.RUnlock()
	if initialized {
		return
	}
	c.anonInitOnce.Do(func() {
		initCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		_ = c.Init(initCtx)
	})
}

// RefreshSession refreshes the Gemini session token under sessionMu protection.
func (c *Client) RefreshSession(ctx context.Context) error {
	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()
	if err := c.refreshSessionTokenCompat(ctx); err != nil {
		return err
	}
	if !c.anonymous {
		c.mu.RLock()
		liveHeader := c.cookieHeader
		c.mu.RUnlock()
		if liveHeader != "" {
			c.syncJarFromHeader(liveHeader)
		}
		c.syncCookiePair(liveHeader)
		_ = c.SaveCachedCookies()
		c.saveLiveSession()
	}
	return nil
}

// RotateCookiesSafe rotates session cookies under sessionMu protection.
func (c *Client) RotateCookiesSafe() error {
	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()
	return c.RotateCookies()
}

func (c *Client) ensureAutoRefresh() {
	if c.autoRefresh {
		c.refreshOnce.Do(func() { go c.startAutoRefresh() })
	}
}

func (c *Client) refreshSessionTokenCompat(ctx context.Context) error {
	if c.refreshSessionTokenFn != nil {
		return c.refreshSessionTokenFn(ctx)
	}
	return c.refreshSessionToken(ctx)
}

func (c *Client) refreshSessionToken(ctx context.Context) error {
	// Use the same transport as the main client (respects proxy)
	tmpClient := &http.Client{
		Transport: c.httpClient.Transport,
		Timeout:   30 * time.Second,
		Jar:       nil, // Cookie header is managed explicitly via cookieStr
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return nil
		},
	}

	extraCookies := ""
	// Variables that need to be in scope for both branches
	var liveAtStart string
	var cookieStr string
	var commonHeaders map[string]string
	var hClient *http.Client

	// Skip live pre-hits when using a mock server (baseInitURL != EndpointInit) or anonymous mode
	if c.baseInitURL == EndpointInit && !c.anonymous {
		reqGoogle, err := http.NewRequestWithContext(ctx, "GET", "https://www.google.com/", nil)
		if err != nil {
			return fmt.Errorf("failed to create request to google.com: %w", err)
		}
		// Use browser-like headers for navigation
		browserHeaders := map[string]string{
			"Accept":                    "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.7",
			"Accept-Language":           "en-US,en;q=0.9",
			"Cache-Control":             "max-age=0",
			"Origin":                    "https://gemini.google.com",
			"Sec-Ch-Ua":                 `"Not_A Brand";v="8", "Chromium";v="120", "Google Chrome";v="120"`,
			"Sec-Ch-Ua-Mobile":          "?0",
			"Sec-Ch-Ua-Platform":        `"Windows"`,
			"Sec-Fetch-Dest":            "document",
			"Sec-Fetch-Mode":            "navigate",
			"Sec-Fetch-Site":            "none",
			"Sec-Fetch-User":            "?1",
			"Upgrade-Insecure-Requests": "1",
			"X-Same-Domain":             "1",
			"User-Agent":                DefaultHeaders["User-Agent"],
		}
		for k, v := range browserHeaders {
			reqGoogle.Header.Set(k, v)
		}
		// Also send the full cookie header so all cookies are sent
		c.mu.RLock()
		configuredCookieHeader := c.configuredCookieHeader
		c.mu.RUnlock()
		if configuredCookieHeader != "" {
			reqGoogle.Header.Set("Cookie", configuredCookieHeader)
		}
		resp1, err := tmpClient.Do(reqGoogle)
		if err == nil {
			parts := []string{}
			for _, ck := range resp1.Cookies() {
				parts = append(parts, fmt.Sprintf("%s=%s", ck.Name, ck.Value))
				if c.httpClient != nil && c.httpClient.Jar != nil && resp1.Request != nil && resp1.Request.URL != nil {
					c.httpClient.Jar.SetCookies(resp1.Request.URL, []*http.Cookie{ck})
				}
			}
			if len(parts) > 0 {
				extraCookies = strings.Join(parts, "; ") + "; "
			}
			resp1.Body.Close()
		}

		c.cookies.mu.RLock()
		psid := c.cookies.Secure1PSID
		psidts := c.cookies.Secure1PSIDTS
		c.cookies.mu.RUnlock()
		c.mu.RLock()
		configuredCookieHeader = c.configuredCookieHeader
		liveAtStart = c.cookieHeader
		c.mu.RUnlock()
		cookieStr = mergeCookieHeaders(extraCookies, configuredCookieHeader, formatPSIDCookieHeader(psid, psidts))

		commonHeaders = browserHeaders

		hClient = &http.Client{
			Transport: c.httpClient.Transport,
			Timeout:   30 * time.Second,
			Jar:       nil, // Cookie header is managed explicitly via cookieStr
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return nil
			},
		}

		req1, _ := http.NewRequestWithContext(ctx, "GET", "https://gemini.google.com/?hl=en", nil)
		for k, v := range commonHeaders {
			req1.Header.Set(k, v)
		}
		req1.Header.Set("Cookie", cookieStr)
		resp1Direct, _ := hClient.Do(req1)
		if resp1Direct != nil {
			cookieStr, _ = applySetCookies(cookieStr, resp1Direct.Cookies())
			if c.httpClient != nil && c.httpClient.Jar != nil && resp1Direct.Request != nil && resp1Direct.Request.URL != nil {
				for _, ck := range resp1Direct.Cookies() {
					c.httpClient.Jar.SetCookies(resp1Direct.Request.URL, []*http.Cookie{ck})
				}
			}
			resp1Direct.Body.Close()
		}
	} else {
		if !c.anonymous {
			c.cookies.mu.RLock()
			psid := c.cookies.Secure1PSID
			psidts := c.cookies.Secure1PSIDTS
			c.cookies.mu.RUnlock()
			c.mu.RLock()
			configuredCookieHeader := c.configuredCookieHeader
			c.mu.RUnlock()
			cookieStr = mergeCookieHeaders("", configuredCookieHeader, formatPSIDCookieHeader(psid, psidts))
		}

		browserHeaders := map[string]string{
			"Accept":                    "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.7",
			"Accept-Language":           "en-US,en;q=0.9",
			"Cache-Control":             "max-age=0",
			"Origin":                    "https://gemini.google.com",
			"Sec-Ch-Ua":                 `"Not_A Brand";v="8", "Chromium";v="120", "Google Chrome";v="120"`,
			"Sec-Ch-Ua-Mobile":          "?0",
			"Sec-Ch-Ua-Platform":        `"Windows"`,
			"Sec-Fetch-Dest":            "document",
			"Sec-Fetch-Mode":            "navigate",
			"Sec-Fetch-Site":            "same-origin",
			"Sec-Fetch-User":            "?1",
			"Upgrade-Insecure-Requests": "1",
			"X-Same-Domain":             "1",
			"User-Agent":                DefaultHeaders["User-Agent"],
		}
		commonHeaders = browserHeaders

		hClient = &http.Client{
			Transport: c.httpClient.Transport,
			Timeout:   30 * time.Second,
			Jar:       nil, // Cookie header is managed explicitly via cookieStr
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return nil
			},
		}
	}

	// Use baseInitURL instead of hardcoded URL
	req2, _ := http.NewRequestWithContext(ctx, "GET", geminiAccountURL(c.baseInitURL, c.authUser)+"?hl=en", nil)
	for k, v := range commonHeaders {
		req2.Header.Set(k, v)
	}
	req2.Header.Set("Sec-Fetch-Site", "same-origin")
	if cookieStr != "" {
		req2.Header.Set("Cookie", cookieStr)
	}
	req2.Header.Set("Referer", "https://gemini.google.com/")

	resp, err := hClient.Do(req2)
	if err != nil {
		return fmt.Errorf("failed to reach gemini app: %w", err)
	}
	defer resp.Body.Close()

	var bodyReader io.ReadCloser = resp.Body
	if strings.Contains(resp.Header.Get("Content-Encoding"), "gzip") {
		gz, err := gzip.NewReader(resp.Body)
		if err == nil {
			bodyReader = gz
			defer gz.Close()
		}
	}

	bodyBytes, _ := io.ReadAll(bodyReader)
	body := string(bodyBytes)

	cookieStr, _ = applySetCookies(cookieStr, resp.Cookies())
	if c.httpClient != nil && c.httpClient.Jar != nil && resp.Request != nil && resp.Request.URL != nil {
		for _, ck := range resp.Cookies() {
			c.httpClient.Jar.SetCookies(resp.Request.URL, []*http.Cookie{ck})
		}
	}

	atToken := ""
	matches := accessTokenRegex.FindStringSubmatch(body)
	if len(matches) < 2 {
		matches = accessTokenFallbackRegex.FindStringSubmatch(body)
	}
	if len(matches) >= 2 {
		atToken = matches[1]
	} else if !c.anonymous {
		errMsg := "authentication failed: SNlM0e not found"
		if strings.Contains(body, "Sign in") || strings.Contains(body, "login") {
			errMsg = "authentication failed: GEMINI_COOKIES is invalid or expired; copy the complete Cookie header from Gemini Web"
		}
		return fmt.Errorf("%s", errMsg)
	}

	pushID := defaultPushID
	if pushMatches := pushIDRegex.FindStringSubmatch(body); len(pushMatches) >= 2 {
		pushID = pushMatches[1]
	}
	buildLabel := ""
	if buildMatches := buildLabelRegex.FindStringSubmatch(body); len(buildMatches) >= 2 {
		buildLabel = buildMatches[1]
	}
	sessionID := ""
	if sessionMatches := sessionIDRegex.FindStringSubmatch(body); len(sessionMatches) >= 2 {
		sessionID = sessionMatches[1]
	}
	language := "en"
	if langMatches := languageRegex.FindStringSubmatch(body); len(langMatches) >= 2 {
		language = langMatches[1]
	}

	c.mu.Lock()
	if c.generationID == "" {
		c.generationID = strings.ToUpper(generateUUID())
	}
	generationID := c.generationID
	c.mu.Unlock()

	var models []geminiModel
	var skipped []string
	var accountMeta geminiAccountMeta
	if c.anonymous {
		models, skipped, accountMeta, err = fetchAnonymousGeminiModels(ctx, hClient, buildLabel, sessionID, language, generationID, c.baseBatchExecURL)
	} else {
		models, skipped, accountMeta, err = fetchGeminiModelsWithMeta(ctx, hClient, atToken, cookieStr, buildLabel, sessionID, language, generationID, c.authUser, c.baseBatchExecURL)
	}
	if err != nil {
		return fmt.Errorf("failed to discover Gemini models: %w", err)
	}
	for _, _ = range skipped {
		// Log skipped models
	}

	c.mu.Lock()
	if !c.anonymous {
		if c.cookieHeader != liveAtStart &&
			cookieHeaderValue(c.cookieHeader, "__Secure-1PSID") == cookieHeaderValue(cookieStr, "__Secure-1PSID") {
			cookieStr, _ = applySetCookies(cookieStr, cookieHeaderChanges(liveAtStart, c.cookieHeader))
		}
		c.at = atToken
		c.cookieHeader = cookieStr
		c.configuredCookieHeader = cookieStr
		c.tierName = accountMeta.TierName
		c.policy = accountMeta.Policy
	} else {
		c.tierName = "Anonymous"
	}
	c.pushID = pushID
	if buildLabel != "" {
		c.buildLabel = buildLabel
	}
	c.sessionID = sessionID
	c.language = language
	c.cachedModels = models
	c.healthy = true
	c.mu.Unlock()

	if !c.anonymous && len(models) > 0 {
		invalidateModelsCacheOnly()
	}

	return nil
}

func (c *Client) startAutoRefresh() {
	ticker := time.NewTicker(c.refreshInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			c.sessionMu.Lock()
			refreshCtx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			rotateErr, sessionErr, healthy := refreshSessionHealth(
				c.RotateCookies,
				func() error { return c.refreshSessionToken(refreshCtx) },
			)
			cancel()
			c.mu.Lock()
			c.healthy = healthy
			c.mu.Unlock()
			c.sessionMu.Unlock()

			if rotateErr != nil {
				log.Printf("gemini-web: cookie rotation warning: %v", rotateErr)
			}
			if sessionErr != nil {
				log.Printf("gemini-web: session refresh warning: %v", sessionErr)
			}

			if sessionErr == nil {
				c.mu.RLock()
				liveHeader := c.cookieHeader
				c.mu.RUnlock()
				c.syncCookiePair(liveHeader)
				c.saveLiveSession()
			}
		case <-c.stopRefresh:
			return
		}
	}
}

func refreshSessionHealth(rotate, refreshToken func() error) (rotateErr, sessionErr error, healthy bool) {
	rotateErr = rotate()
	sessionErr = refreshToken()
	return rotateErr, sessionErr, rotateErr == nil || sessionErr == nil
}

func (c *Client) rotateCompat() error {
	if c.rotateFn != nil {
		return c.rotateFn()
	}
	return c.RotateCookies()
}

func (c *Client) RotateCookies() error {
	c.cookies.mu.Lock()
	psid := c.cookies.Secure1PSID
	psidts := c.cookies.Secure1PSIDTS
	c.cookies.mu.Unlock()

	parts := []string{}
	if psid != "" {
		parts = append(parts, fmt.Sprintf("__Secure-1PSID=%s", psid))
	}
	if psidts != "" {
		parts = append(parts, fmt.Sprintf("__Secure-1PSIDTS=%s", psidts))
	}
	cookieStr := strings.Join(parts, "; ")

	strBody := `[000,"-0000000000000000000"]`
	req, _ := http.NewRequestWithContext(context.Background(), "POST", c.baseRotateURL, strings.NewReader(strBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", DefaultHeaders["User-Agent"])
	req.Header.Set("Cookie", cookieStr)

	hClient := &http.Client{
		Timeout:   5 * time.Second,
		Transport: c.httpClient.Transport,
	}
	resp, err := hClient.Do(req)
	if err != nil {
		return fmt.Errorf("failed to call rotation endpoint: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("rotation failed with status %d", resp.StatusCode)
	}

	found := false
	var rotatedPSID, rotatedPSIDTS string
	for _, cookie := range resp.Cookies() {
		if cookie.Name == "__Secure-1PSIDTS" {
			c.cookies.mu.Lock()
			c.cookies.Secure1PSIDTS = cookie.Value
			c.cookies.UpdatedAt = time.Now()
			c.cookies.Source = cookieSourceRotation
			psidts = cookie.Value
			rotatedPSID = c.cookies.Secure1PSID
			rotatedPSIDTS = c.cookies.Secure1PSIDTS
			found = true
			c.cookies.mu.Unlock()
		}
		if c.httpClient != nil && c.httpClient.Jar != nil && resp.Request != nil && resp.Request.URL != nil {
			c.httpClient.Jar.SetCookies(resp.Request.URL, []*http.Cookie{cookie})
		}
	}
	if found {
		_ = c.writeCachedCookies(rotatedPSID, rotatedPSIDTS)
	}

	if !found {
		// Not an error - existing cookie still valid
	}

	// Update in-memory cookie headers so subsequent requests use fresh cookie immediately
	c.mu.Lock()
	// Update cookie header from response cookies, preserving other cookies
	c.cookieHeader, _ = applySetCookies(c.cookieHeader, resp.Cookies())
	// Fallback: if header is empty, build from captured psid/psidts
	if c.cookieHeader == "" && psid != "" {
		parts := []string{fmt.Sprintf("__Secure-1PSID=%s", psid)}
		if psidts != "" {
			parts = append(parts, fmt.Sprintf("__Secure-1PSIDTS=%s", psidts))
		}
		c.cookieHeader = strings.Join(parts, "; ")
	}
	c.configuredCookieHeader = c.cookieHeader
	c.mu.Unlock()

	return nil
}

func (c *Client) writeCachedCookies(psid, psidts string) error {
	if c.cookieCacheDir == "" || psid == "" || psidts == "" {
		return nil
	}
	c.sessionFileMu.Lock()
	defer c.sessionFileMu.Unlock()
	if err := os.MkdirAll(c.cookieCacheDir, 0o700); err != nil {
		return err
	}
	hash := sha256.Sum256([]byte(psid))
	filename := filepath.Join(c.cookieCacheDir, fmt.Sprintf("psidts_%x.json", hash[:8]))
	data := map[string]string{
		"__Secure-1PSID":   psid,
		"__Secure-1PSIDTS": psidts,
		"updated_at":       time.Now().UTC().Format(time.RFC3339),
	}
	encoded, _ := json.MarshalIndent(data, "", "  ")
	return writeFileAtomic(filename, encoded, 0o600)
}

func (c *Client) GetCookies() *CookieStore {
	c.cookies.mu.RLock()
	defer c.cookies.mu.RUnlock()
	return &CookieStore{
		Secure1PSID:   c.cookies.Secure1PSID,
		Secure1PSIDTS: c.cookies.Secure1PSIDTS,
		UpdatedAt:     c.cookies.UpdatedAt,
		Source:        c.cookies.Source,
	}
}

func (c *Client) UpdateCookies(ctx context.Context, cookieHeader string) error {
	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()

	if c.sessionValidator != nil {
		if err := c.sessionValidator(ctx, cookieHeader); err != nil {
			return err
		}
	}

	c.syncJarFromHeader(cookieHeader)

	// Save previous cookie state in case refreshSessionToken fails
	c.cookies.mu.Lock()
	prevPSID := c.cookies.Secure1PSID
	prevPSIDTS := c.cookies.Secure1PSIDTS
	prevSource := c.cookies.Source
	prevUpdatedAt := c.cookies.UpdatedAt
	c.cookies.Secure1PSID = ""
	c.cookies.Secure1PSIDTS = ""
	c.cookies.Source = cookieSourceAdmin
	c.cookies.UpdatedAt = time.Now()
	for _, part := range strings.Split(cookieHeader, ";") {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(part, "__Secure-1PSID=") {
			c.cookies.Secure1PSID = strings.TrimPrefix(part, "__Secure-1PSID=")
		} else if strings.HasPrefix(part, "__Secure-1PSIDTS=") {
			c.cookies.Secure1PSIDTS = strings.TrimPrefix(part, "__Secure-1PSIDTS=")
		}
	}
	c.cookies.mu.Unlock()

	c.mu.Lock()
	prevConfiguredCookieHeader := c.configuredCookieHeader
	prevCookieHeader := c.cookieHeader
	c.configuredCookieHeader = cookieHeader
	c.cookieHeader = cookieHeader
	c.mu.Unlock()

	if err := c.refreshSessionToken(ctx); err != nil {
		c.cookies.mu.Lock()
		c.cookies.Secure1PSID = prevPSID
		c.cookies.Secure1PSIDTS = prevPSIDTS
		c.cookies.Source = prevSource
		c.cookies.UpdatedAt = prevUpdatedAt
		c.cookies.mu.Unlock()

		c.mu.Lock()
		c.configuredCookieHeader = prevConfiguredCookieHeader
		c.cookieHeader = prevCookieHeader
		c.mu.Unlock()

		if freshJar, jerr := cookiejar.New(nil); jerr == nil && c.httpClient != nil {
			c.httpClient.Jar = freshJar
		}
		if prevCookieHeader != "" {
			c.syncJarFromHeader(prevCookieHeader)
		} else if prevConfiguredCookieHeader != "" {
			c.syncJarFromHeader(prevConfiguredCookieHeader)
		}
		return err
	}

	c.mu.RLock()
	liveHeader := c.cookieHeader
	c.mu.RUnlock()
	if liveHeader != "" {
		c.syncJarFromHeader(liveHeader)
	}
	c.syncCookiePair(liveHeader)
	_ = c.SaveCachedCookies()
	c.saveLiveSession()

	return nil
}

func (c *Client) Close() {
	if c == nil {
		return
	}
	c.closeOnce.Do(func() {
		if c.stopRefresh != nil {
			close(c.stopRefresh)
		}
	})
}

func (c *Client) ListModels() []geminiModel {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cachedModels
}

func (c *Client) IsHealthy() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.healthy
}

func (c *Client) GetAccountTier() (string, string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.anonymous {
		return "Anonymous", ""
	}
	return c.tierName, c.policy
}

const (
	usageInfoCacheTTL = 30 * time.Second
	geminiUsageRPC    = "jSf9Qc"
)

func (c *Client) fetchUsageViaRPC(ctx context.Context) (*GeminiUsageInfo, error) {
	c.mu.RLock()
	at := c.at
	buildLabel := c.buildLabel
	sessionID := c.sessionID
	authUser := c.authUser
	baseBatchExecURL := c.baseBatchExecURL
	c.mu.RUnlock()

	if at == "" || buildLabel == "" {
		return nil, nil
	}
	if baseBatchExecURL == "" {
		baseBatchExecURL = EndpointBatchExec
	}

	query := url.Values{
		"rpcids":      {geminiUsageRPC},
		"source-path": {"/usage"},
		"bl":          {buildLabel},
		"hl":          {"en"},
	}
	if sessionID != "" {
		query.Set("f.sid", sessionID)
	}
	form := url.Values{
		"f.req": {`[[["jSf9Qc","[]",null,"generic"]]]`},
		"at":    {at},
	}

	endpoint := geminiAccountURL(baseBatchExecURL, authUser) + "?" + query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	for name, value := range DefaultHeaders {
		req.Header.Set(name, value)
	}
	req.Header.Set("Origin", "https://gemini.google.com")
	req.Header.Set("Referer", "https://gemini.google.com/usage")

	plainClient := &http.Client{
		Transport: c.httpClient.Transport,
		Timeout:   10 * time.Second,
		Jar:       c.httpClient.Jar,
	}
	resp, err := plainClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("usage RPC returned status %d", resp.StatusCode)
	}

	var reader io.ReadCloser = resp.Body
	if strings.Contains(resp.Header.Get("Content-Encoding"), "gzip") {
		if gz, errGz := gzip.NewReader(resp.Body); errGz == nil {
			reader = gz
			defer gz.Close()
		}
	}

	bodyBytes, err := io.ReadAll(io.LimitReader(reader, 1<<20))
	if err != nil {
		return nil, err
	}
	info, ok := parseGeminiUsageRPC(bodyBytes)
	if !ok || info == nil {
		return nil, nil
	}
	return info, nil
}

func (c *Client) FetchUsageInfo(ctx context.Context) (*GeminiUsageInfo, error) {
	if c == nil || c.anonymous {
		return nil, nil
	}

	c.mu.RLock()
	if c.lastUsageInfo != nil && time.Since(c.lastUsageAt) < usageInfoCacheTTL {
		cached := c.lastUsageInfo
		c.mu.RUnlock()
		return cached, nil
	}
	cookieHeader := c.cookieHeader
	if cookieHeader == "" {
		cookieHeader = c.configuredCookieHeader
	}
	authUser := c.authUser
	c.mu.RUnlock()

	if strings.TrimSpace(cookieHeader) == "" {
		return nil, nil
	}

	// 1. Try fast jSf9Qc batchexecute RPC (~2 KB) first
	if info, err := c.fetchUsageViaRPC(ctx); err == nil && info != nil && len(info.Pools) > 0 {
		c.mu.Lock()
		c.lastUsageInfo = info
		c.lastUsageAt = time.Now()
		c.mu.Unlock()
		return info, nil
	}

	// 2. Fallback to /usage?hl=en HTML parser
	usageURL := "https://gemini.google.com/usage?hl=en"
	if authUser != "" {
		usageURL = fmt.Sprintf("https://gemini.google.com/u/%s/usage?hl=en", url.PathEscape(authUser))
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, usageURL, nil)
	if err != nil {
		return nil, err
	}
	for name, value := range DefaultHeaders {
		req.Header.Set(name, value)
	}

	plainClient := &http.Client{
		Transport: c.httpClient.Transport,
		Timeout:   12 * time.Second,
		Jar:       c.httpClient.Jar,
	}
	resp, err := plainClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("usage page returned status %d", resp.StatusCode)
	}

	var reader io.ReadCloser = resp.Body
	if strings.Contains(resp.Header.Get("Content-Encoding"), "gzip") {
		if gz, errGz := gzip.NewReader(resp.Body); errGz == nil {
			reader = gz
			defer gz.Close()
		}
	}

	bodyBytes, err := io.ReadAll(io.LimitReader(reader, 4<<20))
	if err != nil {
		return nil, err
	}

	info, ok := parseGeminiUsageHTML(string(bodyBytes))
	if !ok || info == nil {
		return nil, nil
	}

	c.mu.Lock()
	c.lastUsageInfo = info
	c.lastUsageAt = time.Now()
	c.mu.Unlock()
	return info, nil
}

func (c *Client) GetSessionInfo() map[string]string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	psid := ""
	c.cookies.mu.RLock()
	psid = c.cookies.Secure1PSID
	c.cookies.mu.RUnlock()
	return map[string]string{
		"at":                 c.at,
		"pushID":             c.pushID,
		"buildLabel":         c.buildLabel,
		"sessionID":          c.sessionID,
		"language":           c.language,
		"generationID":       c.generationID,
		"cookie_fingerprint": cookieFingerprint(psid),
		"anonymous":          fmt.Sprintf("%v", c.anonymous),
	}
}

func (c *Client) DeleteConversation(ctx context.Context, cid string) error {
	if cid == "" || c.anonymous {
		return nil
	}

	c.mu.RLock()
	at := c.at
	buildLabel := c.buildLabel
	sessionID := c.sessionID
	authUser := c.authUser
	baseBatchExecURL := c.baseBatchExecURL
	c.mu.RUnlock()

	if at == "" || buildLabel == "" {
		return nil
	}
	if baseBatchExecURL == "" {
		baseBatchExecURL = EndpointBatchExec
	}

	reqData := [][][]string{
		{
			{"GzXR5e", fmt.Sprintf("[\"%s\"]", cid), "null", "generic"},
		},
	}
	reqJSON, err := json.Marshal(reqData)
	if err != nil {
		return fmt.Errorf("failed to marshal delete conversation request: %w", err)
	}

	query := url.Values{
		"rpcids":      {"GzXR5e"},
		"source-path": {"/chat"},
		"bl":          {buildLabel},
		"hl":          {"en"},
	}
	if sessionID != "" {
		query.Set("f.sid", sessionID)
	}
	form := url.Values{
		"f.req": {string(reqJSON)},
		"at":    {at},
	}

	endpoint := geminiAccountURL(baseBatchExecURL, authUser) + "?" + query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	for name, value := range DefaultHeaders {
		req.Header.Set(name, value)
	}
	req.Header.Set("Origin", "https://gemini.google.com")
	req.Header.Set("Referer", "https://gemini.google.com/")

	plainClient := &http.Client{
		Transport: c.httpClient.Transport,
		Timeout:   10 * time.Second,
		Jar:       c.httpClient.Jar,
	}
	resp, err := plainClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("delete conversation RPC returned status %d", resp.StatusCode)
	}
	return nil
}

func (c *Client) syncCookiePair(cookieHeader string) {
	psid := cookieHeaderValue(cookieHeader, "__Secure-1PSID")
	psidts := cookieHeaderValue(cookieHeader, "__Secure-1PSIDTS")
	if psid != "" || psidts != "" {
		c.cookies.mu.Lock()
		if psid != "" {
			c.cookies.Secure1PSID = psid
		}
		if psidts != "" {
			c.cookies.Secure1PSIDTS = psidts
		}
		c.cookies.UpdatedAt = time.Now()
		c.cookies.mu.Unlock()
	}
	if c.cookieCacheDir == "" || psid == "" || psidts == "" {
		return
	}
	_ = c.writeCachedCookies(psid, psidts)
}

func (c *Client) LoadCachedCookies() (string, error) {
	if c.cookieCacheDir == "" {
		return "", errors.New("no cookie cache dir")
	}
	c.cookies.mu.RLock()
	psid := c.cookies.Secure1PSID
	c.cookies.mu.RUnlock()
	if psid == "" {
		return "", errors.New("no PSID to look up")
	}
	hash := sha256.Sum256([]byte(psid))
	filename := filepath.Join(c.cookieCacheDir, fmt.Sprintf("psidts_%x.json", hash[:8]))
	data, err := os.ReadFile(filename)
	if err != nil {
		return "", err
	}
	var cached map[string]string
	if err := json.Unmarshal(data, &cached); err != nil {
		return "", err
	}
	return cached["__Secure-1PSIDTS"], nil
}

func (c *Client) SaveCachedCookies() error {
	c.cookies.mu.RLock()
	psid := c.cookies.Secure1PSID
	psidts := c.cookies.Secure1PSIDTS
	c.cookies.mu.RUnlock()
	return c.writeCachedCookies(psid, psidts)
}

func (c *Client) loadPushedSession() (string, bool) {
	if c.cookieCacheDir == "" {
		return "", false
	}
	c.cookies.mu.RLock()
	psid := cleanCookie(c.cookies.Secure1PSID)
	c.cookies.mu.RUnlock()
	if psid == "" {
		c.mu.RLock()
		psid = cleanCookie(cookieHeaderValue(c.configuredCookieHeader, "__Secure-1PSID"))
		c.mu.RUnlock()
	}
	if psid == "" {
		return "", false
	}
	hash := sha256.Sum256([]byte(psid))
	filename := filepath.Join(c.cookieCacheDir, fmt.Sprintf("session_%x.json", hash[:8]))
	data, err := os.ReadFile(filename)
	if err != nil {
		return "", false
	}
	return string(data), true
}

func (c *Client) usePushedSession(sessionJSON string) {
	var session map[string]string
	if err := json.Unmarshal([]byte(sessionJSON), &session); err != nil {
		return
	}
	c.cookies.mu.Lock()
	if v, ok := session["__Secure-1PSID"]; ok {
		c.cookies.Secure1PSID = v
	}
	if v, ok := session["__Secure-1PSIDTS"]; ok {
		c.cookies.Secure1PSIDTS = v
	}
	if v, ok := session["source"]; ok {
		c.cookies.Source = v
	}
	if v, ok := session["updated_at"]; ok {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			c.cookies.UpdatedAt = t
		}
	}
	c.cookies.mu.Unlock()
	googleURL, _ := url.Parse("https://google.com")
	c.httpClient.Jar.SetCookies(googleURL, c.cookies.ToHTTPCookies())

	c.mu.Lock()
	if v, ok := session["at"]; ok {
		c.at = v
	}
	if v, ok := session["pushID"]; ok {
		c.pushID = v
	}
	if v, ok := session["buildLabel"]; ok {
		c.buildLabel = v
	}
	if v, ok := session["sessionID"]; ok {
		c.sessionID = v
	}
	if v, ok := session["language"]; ok {
		c.language = v
	}
	if v, ok := session["generationID"]; ok {
		c.generationID = v
	}
	var restoredHeader string
	if v, ok := session["cookieHeader"]; ok {
		c.cookieHeader = v
		if v != "" {
			c.configuredCookieHeader = v
			restoredHeader = v
		}
	}
	c.mu.Unlock()
	if restoredHeader != "" {
		c.syncJarFromHeader(restoredHeader)
	}
}

// ============================================================================
// Client pool and helper functions (used by auth_management.go, plugin.go, tests)
// ============================================================================

const maxClientPoolSize = 64

var (
	clientPoolMu       sync.RWMutex
	clientPool         = make(map[string]*Client)
	clientPoolLastUsed = make(map[string]time.Time)
)

func evictOldestClientsLocked(maxSize int, keepKey string) []*Client {
	if maxSize <= 0 || len(clientPool) <= maxSize {
		return nil
	}
	var evicted []*Client
	for len(clientPool) > maxSize {
		oldestKey := ""
		var oldestTime time.Time
		for k := range clientPool {
			if k == keepKey {
				continue
			}
			t := clientPoolLastUsed[k]
			if oldestKey == "" || t.Before(oldestTime) {
				oldestKey = k
				oldestTime = t
			}
		}
		if oldestKey == "" {
			break
		}
		if c := clientPool[oldestKey]; c != nil {
			evicted = append(evicted, c)
		}
		delete(clientPool, oldestKey)
		delete(clientPoolLastUsed, oldestKey)
	}
	return evicted
}

func cleanupClientPool(activeKeys map[string]bool, maxSize int) {
	var toClose []*Client
	clientPoolMu.Lock()
	if activeKeys != nil {
		for k, c := range clientPool {
			if !activeKeys[k] {
				delete(clientPool, k)
				delete(clientPoolLastUsed, k)
				if c != nil {
					toClose = append(toClose, c)
				}
			}
		}
	}
	toClose = append(toClose, evictOldestClientsLocked(maxSize, "")...)
	clientPoolMu.Unlock()

	for _, c := range toClose {
		c.Close()
	}
}

func getClientKey(cfg pluginConfig, authMetadata map[string]any) string {
	authUser := strings.TrimSpace(cfg.AuthUser)
	proxy := strings.TrimSpace(cfg.Proxy)
	cookies := strings.TrimSpace(cfg.Cookies)
	psid := cleanCookie(cfg.Secure1PSID)
	home := ""

	if authMetadata != nil {
		if v, ok := authMetadata["auth_user"].(string); ok && strings.TrimSpace(v) != "" {
			authUser = strings.TrimSpace(v)
		}
		if v, ok := authMetadata["proxy"].(string); ok && strings.TrimSpace(v) != "" {
			proxy = strings.TrimSpace(v)
		}
		if v, ok := authMetadata["cookies"].(string); ok && strings.TrimSpace(v) != "" {
			cookies = strings.TrimSpace(v)
		}
		if v, ok := authMetadata["secure_1psid"].(string); ok && strings.TrimSpace(v) != "" {
			psid = cleanCookie(v)
		}
		if v, ok := authMetadata["home"].(string); ok && strings.TrimSpace(v) != "" {
			home = strings.TrimSpace(v)
		}
	}

	if psid == "" && cookies != "" {
		psid = cleanCookie(cookieHeaderValue(cookies, "__Secure-1PSID"))
	}

	var base string
	switch {
	case psid != "":
		base = "psid:" + cookieHeaderHash(psid)
	case cookies != "":
		base = "cookie:" + cookieHeaderHash(cookies)
	case home != "":
		base = "home:" + home
	case authMetadata == nil:
		if cfg.AllowAnonymous {
			base = "anonymous"
		} else {
			base = "home:" + cfg.CookieCacheDir
		}
	default:
		if anon, _ := authMetadata["anonymous"].(bool); anon || cfg.AllowAnonymous {
			base = "anonymous"
		} else {
			base = "default"
		}
	}

	if authUser != "" {
		base += "|u=" + authUser
	}
	if proxy != "" {
		base += "|p=" + cookieHeaderHash(proxy)[:12]
	}
	return base
}

func getOrCreateClient(cfg pluginConfig, authMetadata map[string]any) (*Client, error) {
	cfg, err := withAccount(cfg, authMetadata)
	if err != nil {
		return nil, err
	}

	key := getClientKey(cfg, authMetadata)

	clientPoolMu.Lock()
	if client, ok := clientPool[key]; ok {
		clientPoolLastUsed[key] = time.Now()
		clientPoolMu.Unlock()
		return client, nil
	}

	// Determine if anonymous from config
	anonymous := cfg.AllowAnonymous && cfg.Cookies == "" && cfg.Secure1PSID == ""
	client, err := NewClient(cfg, anonymous)
	if err != nil {
		clientPoolMu.Unlock()
		return nil, err
	}

	clientPool[key] = client
	clientPoolLastUsed[key] = time.Now()
	evicted := evictOldestClientsLocked(maxClientPoolSize, key)
	clientPoolMu.Unlock()

	for _, c := range evicted {
		c.Close()
	}
	return client, nil
}

func getClientForRequest(cfg pluginConfig, authMetadata map[string]any) (*Client, error) {
	return getOrCreateClient(cfg, authMetadata)
}

func getAllClients() map[string]*Client {
	clientPoolMu.RLock()
	defer clientPoolMu.RUnlock()
	// Return a copy to avoid external modification
	clients := make(map[string]*Client, len(clientPool))
	for k, v := range clientPool {
		clients[k] = v
	}
	return clients
}

func getPooledClientByKey(key string) (*Client, bool) {
	if key == "" {
		return nil, false
	}
	clientPoolMu.RLock()
	client, ok := clientPool[key]
	clientPoolMu.RUnlock()
	return client, ok
}

func shutdownAllClients() {
	clientPoolMu.Lock()
	toClose := make([]*Client, 0, len(clientPool))
	for _, c := range clientPool {
		if c != nil {
			toClose = append(toClose, c)
		}
	}
	clientPool = make(map[string]*Client)
	clientPoolLastUsed = make(map[string]time.Time)
	clientPoolMu.Unlock()

	for _, c := range toClose {
		c.Close()
	}
}

// ============================================================================
// Cookie helpers
// ============================================================================

func cleanCookie(v string) string {
	v = strings.TrimSpace(v)
	v = strings.Trim(v, "\"'")
	return v
}

func formatPSIDCookieHeader(psid, psidts string) string {
	var parts []string
	if psid != "" {
		parts = append(parts, "__Secure-1PSID="+psid)
	}
	if psidts != "" {
		parts = append(parts, "__Secure-1PSIDTS="+psidts)
	}
	return strings.Join(parts, "; ")
}

func mergeCookieHeaders(headers ...string) string {
	var parts []string
	seen := make(map[string]bool)
	// Process in reverse so last occurrence wins
	for i := len(headers) - 1; i >= 0; i-- {
		h := strings.TrimSpace(headers[i])
		if h == "" {
			continue
		}
		for _, part := range strings.Split(h, ";") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			name := part
			if idx := strings.Index(part, "="); idx >= 0 {
				name = strings.TrimSpace(part[:idx])
				val := strings.TrimSpace(part[idx+1:])
				if name == "" || val == "" {
					continue
				}
			}
			if !seen[name] {
				seen[name] = true
				parts = append(parts, part)
			}
		}
	}
	// Reverse back to original order
	for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
		parts[i], parts[j] = parts[j], parts[i]
	}
	return strings.Join(parts, "; ")
}

func applySetCookies(header string, cookies []*http.Cookie) (string, bool) {
	changed := false
	for _, ck := range cookies {
		if ck == nil {
			continue
		}
		name := ck.Name
		value := ck.Value
		if name == "" {
			continue
		}
		if ck.MaxAge < 0 || value == "" {
			var newParts []string
			removed := false
			for _, part := range strings.Split(header, ";") {
				part = strings.TrimSpace(part)
				if part == "" {
					continue
				}
				if strings.HasPrefix(part, name+"=") {
					removed = true
					continue
				}
				newParts = append(newParts, part)
			}
			if removed {
				header = strings.Join(newParts, "; ")
				changed = true
			}
			continue
		}
		// Check if cookie already exists with same value
		existing := cookieHeaderValue(header, name)
		if existing == value {
			continue
		}
		changed = true
		// Remove old cookie if present
		var newParts []string
		for _, part := range strings.Split(header, ";") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			if !strings.HasPrefix(part, name+"=") {
				newParts = append(newParts, part)
			}
		}
		header = strings.Join(newParts, "; ")
		if header != "" {
			header += "; "
		}
		header += name + "=" + value
	}
	return header, changed
}

func cookieHeaderValue(header, name string) string {
	for _, part := range strings.Split(header, ";") {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(part, name+"=") {
			return strings.TrimPrefix(part, name+"=")
		}
	}
	return ""
}

func cookieHeaderChanges(before, after string) []*http.Cookie {
	var changes []*http.Cookie
	afterMap := make(map[string]string)
	for _, part := range strings.Split(after, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if idx := strings.Index(part, "="); idx >= 0 {
			name := strings.TrimSpace(part[:idx])
			value := strings.TrimSpace(part[idx+1:])
			afterMap[name] = value
		}
	}

	beforeMap := make(map[string]string)
	for _, part := range strings.Split(before, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if idx := strings.Index(part, "="); idx >= 0 {
			name := strings.TrimSpace(part[:idx])
			value := strings.TrimSpace(part[idx+1:])
			beforeMap[name] = value
		}
	}

	for name, value := range afterMap {
		if beforeMap[name] != value {
			changes = append(changes, &http.Cookie{Name: name, Value: value, Domain: ".google.com", Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteNoneMode})
		}
	}
	return changes
}

// ============================================================================
// Client methods
// ============================================================================

func (c *Client) saveLiveSession() {
	if c.cookieCacheDir == "" {
		return
	}
	c.cookies.mu.RLock()
	psid := c.cookies.Secure1PSID
	psidts := c.cookies.Secure1PSIDTS
	c.cookies.mu.RUnlock()

	c.mu.RLock()
	cookieHeader := c.cookieHeader
	at := c.at
	pushID := c.pushID
	buildLabel := c.buildLabel
	sessionID := c.sessionID
	language := c.language
	generationID := c.generationID
	c.mu.RUnlock()

	if psid == "" {
		return
	}
	if psidts == "" && cookieHeader != "" {
		psidts = cookieHeaderValue(cookieHeader, "__Secure-1PSIDTS")
	}

	c.sessionFileMu.Lock()
	defer c.sessionFileMu.Unlock()

	// Ensure cache directory exists
	_ = os.MkdirAll(c.cookieCacheDir, 0o700)

	hash := sha256.Sum256([]byte(psid))
	filename := filepath.Join(c.cookieCacheDir, fmt.Sprintf("session_%x.json", hash[:8]))

	session := map[string]string{
		"__Secure-1PSID":   psid,
		"__Secure-1PSIDTS": psidts,
		"cookieHeader":     cookieHeader,
		"at":               at,
		"pushID":           pushID,
		"buildLabel":       buildLabel,
		"sessionID":        sessionID,
		"language":         language,
		"generationID":     generationID,
		"updated_at":       time.Now().UTC().Format(time.RFC3339),
	}

	encoded, _ := json.MarshalIndent(session, "", "  ")
	_ = writeFileAtomic(filename, encoded, 0o600)
}
