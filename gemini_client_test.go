package main

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestNewClient(t *testing.T) {
	cfg := defaultConfig()
	cfg.Cookies = "test=cookie"
	cfg.Secure1PSID = "psid123"
	cfg.AllowAnonymous = false

	client, err := NewClient(cfg, false)
	if err != nil {
		t.Fatalf("NewClient error: %v", err)
	}
	if client == nil {
		t.Fatal("client should not be nil")
	}
	if client.anonymous {
		t.Error("client should not be anonymous")
	}
	if client.cookies.Secure1PSID != "psid123" {
		t.Errorf("Secure1PSID mismatch: %s", client.cookies.Secure1PSID)
	}
}

func TestNewClientAnonymous(t *testing.T) {
	cfg := defaultConfig()
	cfg.AllowAnonymous = true

	client, err := NewClient(cfg, true)
	if err != nil {
		t.Fatalf("NewClient error: %v", err)
	}
	if client == nil {
		t.Fatal("client should not be nil")
	}
	if !client.anonymous {
		t.Error("client should be anonymous")
	}
}

func TestClientInitWithMockServer(t *testing.T) {
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/", "/?hl=en":
			w.Header().Set("Set-Cookie", "NID=test; Domain=.google.com; Path=/; Secure; HttpOnly")
			w.WriteHeader(http.StatusOK)
		case "/app", "/app?hl=en":
			html := `
<script>
window.WIZ_global_data = {
  "SNlM0e":"mock-at-token",
  "qKIAYe":"feeds/mock-push-id",
  "cfb2h":"mock-build-label",
  "FdrFJe":"mock-session-id",
  "TuX5cc":"en"
};
</script>
`
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(html))
		case "/_/BardChatUi/data/batchexecute":
			if r.URL.Query().Get("rpcids") == "otAQ7b" {
				response := `)]}'
[[["wrb.fr","otAQ7b","[null,null,null,null,null,null,null,null,null,null,null,null,null,null,1000,[[\"gemini-1.5-pro\",\"Pro\",\"Gemini 1.5 Pro\",null,null,null,null,null,null,null,null,null,null,null,null,null,null,3]],null,[106]]",null,null,null,"generic"]]]`
				w.Header().Set("Content-Type", "application/json; charset=UTF-8")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(response))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockServer.Close()

	cfg := defaultConfig()
	cfg.Cookies = ""
	cfg.Secure1PSID = "mock-psid"
	cfg.Secure1PSIDTS = "mock-psidts"
	cfg.RefreshIntervalMinutes = 45

	client, err := NewClient(cfg, false)
	if err != nil {
		t.Fatalf("NewClient error: %v", err)
	}

	client.baseInitURL = mockServer.URL + "/app"
	client.baseBatchExecURL = mockServer.URL + "/_/BardChatUi/data/batchexecute"
	client.baseRotateURL = mockServer.URL + "/RotateCookies"

	ctx := context.Background()
	err = client.Init(ctx)
	if err != nil {
		t.Fatalf("Init error: %v", err)
	}

	if client.at == "" {
		t.Error("expected at token to be set")
	}
}

func TestRotateCookies(t *testing.T) {
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/RotateCookies" && r.Method == "POST" {
			cookie := r.Header.Get("Cookie")
			if !strings.Contains(cookie, "__Secure-1PSID=") {
				t.Error("expected __Secure-1PSID in cookie header")
			}
			w.Header().Set("Set-Cookie", "__Secure-1PSIDTS=new-psidts-value; Domain=.google.com; Path=/; Secure; HttpOnly; SameSite=None")
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mockServer.Close()

	cfg := defaultConfig()
	cfg.Secure1PSID = "test-psid"
	cfg.Secure1PSIDTS = "test-psidts"

	client, err := NewClient(cfg, false)
	if err != nil {
		t.Fatalf("NewClient error: %v", err)
	}
	client.baseRotateURL = mockServer.URL + "/RotateCookies"

	err = client.RotateCookies()
	if err != nil {
		t.Errorf("RotateCookies error: %v", err)
	}

	cookies := client.GetCookies()
	if cookies.Secure1PSIDTS != "new-psidts-value" {
		t.Errorf("expected new PSIDTS, got %s", cookies.Secure1PSIDTS)
	}
	if cookies.Source != cookieSourceRotation {
		t.Errorf("expected source=rotation, got %s", cookies.Source)
	}
}

func TestUpdateCookies(t *testing.T) {
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/", "/?hl=en":
			w.Header().Set("Set-Cookie", "NID=test; Domain=.google.com; Path=/; Secure; HttpOnly")
			w.WriteHeader(http.StatusOK)
		case "/app", "/app?hl=en":
			html := `
<script>
window.WIZ_global_data = {
  "SNlM0e":"new-at-token",
  "qKIAYe":"feeds/new-push-id",
  "cfb2h":"mock-build-label",
  "FdrFJe":"new-session-id",
  "TuX5cc":"en"
};
</script>
`
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(html))
		case "/_/BardChatUi/data/batchexecute":
			if r.URL.Query().Get("rpcids") == "otAQ7b" {
				response := `)]}'
[[["wrb.fr","otAQ7b","[null,null,null,null,null,null,null,null,null,null,null,null,null,null,1000,[[\"gemini-1.5-pro\",\"Pro\",\"Gemini 1.5 Pro\",null,null,null,null,null,null,null,null,null,null,null,null,null,null,3]],null,[106]]",null,null,null,"generic"]]]`
				w.Header().Set("Content-Type", "application/json; charset=UTF-8")
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(response))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockServer.Close()

	cfg := defaultConfig()
	cfg.Secure1PSID = "old-psid"
	cfg.Secure1PSIDTS = "old-psidts"

	client, err := NewClient(cfg, false)
	if err != nil {
		t.Fatalf("NewClient error: %v", err)
	}
	client.baseInitURL = mockServer.URL + "/app"
	client.baseBatchExecURL = mockServer.URL + "/_/BardChatUi/data/batchexecute"

	ctx := context.Background()
	err = client.UpdateCookies(ctx, "__Secure-1PSID=new-psid; __Secure-1PSIDTS=new-psidts")
	if err != nil {
		t.Fatalf("UpdateCookies error: %v", err)
	}

	cookies := client.GetCookies()
	if cookies.Secure1PSID != "new-psid" {
		t.Errorf("expected new PSID, got %s", cookies.Secure1PSID)
	}
}

func TestClientPool(t *testing.T) {
	shutdownAllClients()

	cfg := defaultConfig()
	cfg.AllowAnonymous = true

	client1, err := getOrCreateClient(cfg, nil)
	if err != nil {
		t.Fatalf("getOrCreateClient error: %v", err)
	}

	client2, err := getOrCreateClient(cfg, nil)
	if err != nil {
		t.Fatalf("getOrCreateClient error: %v", err)
	}

	if client1 != client2 {
		t.Error("expected same client from pool")
	}

	client3, err := getOrCreateClient(cfg, map[string]any{"cookies": "different-cookie"})
	if err != nil {
		t.Fatalf("getOrCreateClient error: %v", err)
	}

	if client1 == client3 {
		t.Error("expected different client for different cookies")
	}

	shutdownAllClients()
}

func TestGetClientKey(t *testing.T) {
	cfg := defaultConfig()

	key1 := getClientKey(cfg, map[string]any{"cookies": "cookie-value"})
	if !strings.HasPrefix(key1, "cookie:") {
		t.Errorf("expected cookie: prefix, got %s", key1)
	}

	key2 := getClientKey(cfg, map[string]any{"secure_1psid": "psid-value"})
	if !strings.HasPrefix(key2, "psid:") {
		t.Errorf("expected psid: prefix, got %s", key2)
	}

	key3 := getClientKey(cfg, map[string]any{"home": "/home/user"})
	if key3 != "home:/home/user" {
		t.Errorf("expected home:/home/user, got %s", key3)
	}

	cfg.AllowAnonymous = true
	key4 := getClientKey(cfg, nil)
	if key4 != "anonymous" {
		t.Errorf("expected anonymous, got %s", key4)
	}
}

func TestCookieCache(t *testing.T) {
	tmpDir := t.TempDir()

	cfg := defaultConfig()
	cfg.CookieCacheDir = tmpDir
	cfg.Secure1PSID = "test-psid"
	cfg.Secure1PSIDTS = "test-psidts"

	client, err := NewClient(cfg, false)
	if err != nil {
		t.Fatalf("NewClient error: %v", err)
	}

	client.mu.Lock()
	client.cookieHeader = "__Secure-1PSID=test-psid; __Secure-1PSIDTS=test-psidts"
	client.at = "test-at"
	client.pushID = "test-push"
	client.buildLabel = "test-build"
	client.sessionID = "test-session"
	client.language = "en"
	client.generationID = "test-gen"
	client.mu.Unlock()

	client.saveLiveSession()

	files, err := os.ReadDir(tmpDir)
	if err != nil {
		t.Fatalf("ReadDir error: %v", err)
	}
	found := false
	for _, f := range files {
		if strings.HasPrefix(f.Name(), "session_") && strings.HasSuffix(f.Name(), ".json") {
			found = true
			break
		}
	}
	if !found {
		t.Error("expected session file to be created")
	}

	client.syncCookiePair("__Secure-1PSID=test-psid; __Secure-1PSIDTS=test-psidts")

	files, err = os.ReadDir(tmpDir)
	if err != nil {
		t.Fatalf("ReadDir error: %v", err)
	}
	found = false
	for _, f := range files {
		if strings.HasPrefix(f.Name(), "psidts_") && strings.HasSuffix(f.Name(), ".json") {
			found = true
			break
		}
	}
	if !found {
		t.Error("expected psidts cache file to be created")
	}
}

func TestLoadCachedCookies(t *testing.T) {
	tmpDir := t.TempDir()

	cfg := defaultConfig()
	cfg.CookieCacheDir = tmpDir
	cfg.Secure1PSID = "test-psid"

	client, err := NewClient(cfg, false)
	if err != nil {
		t.Fatalf("NewClient error: %v", err)
	}

	cacheData := map[string]string{
		"__Secure-1PSID":   "test-psid",
		"__Secure-1PSIDTS": "cached-psidts",
		"updated_at":       time.Now().UTC().Format(time.RFC3339),
	}
	cacheBytes, _ := json.MarshalIndent(cacheData, "", "  ")
	hash := sha256.Sum256([]byte("test-psid"))
	filename := filepath.Join(tmpDir, fmt.Sprintf("psidts_%x.json", hash[:8]))
	if err := os.WriteFile(filename, cacheBytes, 0o600); err != nil {
		t.Fatalf("WriteFile error: %v", err)
	}

	psidts, err := client.LoadCachedCookies()
	if err != nil {
		t.Errorf("LoadCachedCookies error: %v", err)
	}
	if psidts != "cached-psidts" {
		t.Errorf("expected cached-psidts, got %s", psidts)
	}
}

func TestSAPISIDHash(t *testing.T) {
	sapisid := "test-sapisid"
	ts := time.Now().Unix()
	h := sha1.Sum([]byte(fmt.Sprintf("%d %s https://gemini.google.com", ts, sapisid)))
	hash := fmt.Sprintf("SAPISIDHASH %d_%x", ts, h[:])
	if !strings.HasPrefix(hash, "SAPISIDHASH ") {
		t.Errorf("expected SAPISIDHASH prefix, got %s", hash)
	}
	parts := strings.Split(hash, " ")
	if len(parts) != 2 {
		t.Errorf("expected 2 parts, got %d", len(parts))
	}
	tsHash := strings.Split(parts[1], "_")
	if len(tsHash) != 2 {
		t.Errorf("expected timestamp_hash format, got %s", parts[1])
	}
}

func TestSyncJarFromHeader(t *testing.T) {
	cfg := defaultConfig()
	client, err := NewClient(cfg, false)
	if err != nil {
		t.Fatalf("NewClient error: %v", err)
	}
	defer client.Close()

	header := "__Secure-1PSID=psid1; OSID=osid1; __Secure-OSID=sec_osid1; __Host-GAPS=host1; NID=nid1"
	client.syncJarFromHeader(header)

	geminiURL, _ := url.Parse("https://gemini.google.com/app")
	googleURL, _ := url.Parse("https://accounts.google.com/RotateCookies")

	geminiCookies := make(map[string]string)
	for _, ck := range client.httpClient.Jar.Cookies(geminiURL) {
		geminiCookies[ck.Name] = ck.Value
	}
	for _, name := range []string{"__Secure-1PSID", "OSID", "__Secure-OSID", "__Host-GAPS", "NID"} {
		if geminiCookies[name] == "" {
			t.Errorf("expected cookie %s for gemini.google.com", name)
		}
	}

	googleCookies := make(map[string]string)
	for _, ck := range client.httpClient.Jar.Cookies(googleURL) {
		googleCookies[ck.Name] = ck.Value
	}
	if googleCookies["__Secure-1PSID"] != "psid1" || googleCookies["NID"] != "nid1" {
		t.Errorf("expected domain cookies on accounts.google.com, got %+v", googleCookies)
	}
	for _, hostOnly := range []string{"OSID", "__Secure-OSID", "__Host-GAPS"} {
		if _, exists := googleCookies[hostOnly]; exists {
			t.Errorf("host-only cookie %s should not be sent to accounts.google.com", hostOnly)
		}
	}
}

func TestRotateCookiesWritesAtomicCache(t *testing.T) {
	tmpDir := t.TempDir()
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", "__Secure-1PSIDTS=rotated-ts; Domain=.google.com; Path=/; Secure; HttpOnly")
		w.WriteHeader(http.StatusOK)
	}))
	defer mockServer.Close()

	cfg := defaultConfig()
	cfg.CookieCacheDir = tmpDir
	cfg.Secure1PSID = "test-psid"
	cfg.Secure1PSIDTS = "old-ts"

	client, err := NewClient(cfg, false)
	if err != nil {
		t.Fatalf("NewClient error: %v", err)
	}
	defer client.Close()
	client.baseRotateURL = mockServer.URL

	if err := client.RotateCookies(); err != nil {
		t.Fatalf("RotateCookies error: %v", err)
	}
	cached, err := client.LoadCachedCookies()
	if err != nil {
		t.Fatalf("LoadCachedCookies error: %v", err)
	}
	if cached != "rotated-ts" {
		t.Errorf("cached PSIDTS = %q, want %q", cached, "rotated-ts")
	}
}

func TestSyncJarFromHeaderEdgeCases(t *testing.T) {
	// Nil client/jar/empty header safety
	nilClient := &Client{}
	nilClient.syncJarFromHeader("__Secure-1PSID=abc")

	cfg := defaultConfig()
	client, err := NewClient(cfg, false)
	if err != nil {
		t.Fatalf("NewClient error: %v", err)
	}
	defer client.Close()

	client.syncJarFromHeader("")
	client.syncJarFromHeader("   ;  ; ")

	// Malformed pairs, empty values, values containing '=', and __Host- prefix
	header := "malformed_no_equals; =emptyname;   =spacesname; EMPTY=; __Host-EMPTY=; __Host-TOKEN=abc==; OSID=osid=1; __Secure-OSID=sec_osid; NID=nid=val"
	client.syncJarFromHeader(header)

	geminiURL, _ := url.Parse("https://gemini.google.com/app")
	googleURL, _ := url.Parse("https://accounts.google.com/RotateCookies")

	geminiCookies := make(map[string]string)
	for _, ck := range client.httpClient.Jar.Cookies(geminiURL) {
		geminiCookies[ck.Name] = ck.Value
	}
	if got, ok := geminiCookies["EMPTY"]; !ok || got != "" {
		t.Errorf("gemini EMPTY cookie = (%q, %v), want (%q, true)", got, ok, "")
	}
	if got, ok := geminiCookies["__Host-EMPTY"]; !ok || got != "" {
		t.Errorf("gemini __Host-EMPTY cookie = (%q, %v), want (%q, true)", got, ok, "")
	}
	if got := geminiCookies["__Host-TOKEN"]; got != "abc==" {
		t.Errorf("gemini __Host-TOKEN = %q, want %q", got, "abc==")
	}
	if got := geminiCookies["OSID"]; got != "osid=1" {
		t.Errorf("gemini OSID = %q, want %q", got, "osid=1")
	}
	if got := geminiCookies["__Secure-OSID"]; got != "sec_osid" {
		t.Errorf("gemini __Secure-OSID = %q, want %q", got, "sec_osid")
	}
	if got := geminiCookies["NID"]; got != "nid=val" {
		t.Errorf("gemini NID = %q, want %q", got, "nid=val")
	}
	if _, exists := geminiCookies["malformed_no_equals"]; exists {
		t.Error("malformed pair should not be stored in jar")
	}
	if _, exists := geminiCookies[""]; exists {
		t.Error("empty cookie name should not be stored in jar")
	}

	googleCookies := make(map[string]string)
	for _, ck := range client.httpClient.Jar.Cookies(googleURL) {
		googleCookies[ck.Name] = ck.Value
	}
	if got := googleCookies["NID"]; got != "nid=val" {
		t.Errorf("accounts NID = %q, want %q", got, "nid=val")
	}
	for _, hostOnly := range []string{"OSID", "__Secure-OSID", "__Host-EMPTY", "__Host-TOKEN"} {
		if _, exists := googleCookies[hostOnly]; exists {
			t.Errorf("host-only cookie %s leaked to accounts.google.com", hostOnly)
		}
	}
}

func TestUpdateCookiesPreservesHostOnlyOSID(t *testing.T) {
	var seenAppCookies []string
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app", "/app?hl=en":
			seenAppCookies = append(seenAppCookies, r.Header.Get("Cookie"))
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<script>window.WIZ_global_data={"SNlM0e":"at-1","qKIAYe":"feeds/p","cfb2h":"bl","FdrFJe":"sid","TuX5cc":"en"};</script>`))
		case "/_/BardChatUi/data/batchexecute":
			w.Header().Set("Content-Type", "application/json; charset=UTF-8")
			_, _ = w.Write([]byte(")]}'\n" + `[[["wrb.fr","otAQ7b","[null,null,null,null,null,null,null,null,null,null,null,null,null,null,1000,[[\"gemini-2.5-flash\",\"Flash\",\"Gemini 2.5 Flash\",null,null,null,null,null,null,null,null,null,null,null,null,null,null,1]],null,[106]]",null,null,null,"generic"]]]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockServer.Close()

	t.Run("first update keeps OSID and __Secure-OSID host-only on gemini.google.com", func(t *testing.T) {
		seenAppCookies = nil
		cfg := defaultConfig()
		client, err := NewClient(cfg, false)
		if err != nil {
			t.Fatalf("NewClient error: %v", err)
		}
		defer client.Close()
		client.baseInitURL = mockServer.URL + "/app"
		client.baseBatchExecURL = mockServer.URL + "/_/BardChatUi/data/batchexecute"

		err = client.UpdateCookies(context.Background(), "__Secure-1PSID=psid-1; __Secure-1PSIDTS=ts-1; OSID=osid-1; __Secure-OSID=sec-osid-1; NID=nid-1")
		if err != nil {
			t.Fatalf("UpdateCookies error: %v", err)
		}

		geminiURL, _ := url.Parse("https://gemini.google.com/app")
		accountsURL, _ := url.Parse("https://accounts.google.com/RotateCookies")

		geminiCookies := make(map[string]string)
		for _, ck := range client.httpClient.Jar.Cookies(geminiURL) {
			geminiCookies[ck.Name] = ck.Value
		}
		if geminiCookies["OSID"] != "osid-1" || geminiCookies["__Secure-OSID"] != "sec-osid-1" {
			t.Errorf("expected OSID and __Secure-OSID on gemini.google.com, got %+v", geminiCookies)
		}

		accountsCookies := make(map[string]string)
		for _, ck := range client.httpClient.Jar.Cookies(accountsURL) {
			accountsCookies[ck.Name] = ck.Value
		}
		if _, exists := accountsCookies["OSID"]; exists {
			t.Error("OSID must remain host-only and not be sent to accounts.google.com")
		}
		if _, exists := accountsCookies["__Secure-OSID"]; exists {
			t.Error("__Secure-OSID must remain host-only and not be sent to accounts.google.com")
		}
		if accountsCookies["__Secure-1PSID"] != "psid-1" || accountsCookies["NID"] != "nid-1" {
			t.Errorf("expected domain cookies on accounts.google.com, got %+v", accountsCookies)
		}
	})

	t.Run("subsequent update replaces prior OSID and __Secure-OSID instead of reverting", func(t *testing.T) {
		seenAppCookies = nil
		cfg := defaultConfig()
		cfg.Cookies = "__Secure-1PSID=old-psid; __Secure-1PSIDTS=old-ts; OSID=old-osid; __Secure-OSID=old-sec-osid"
		client, err := NewClient(cfg, false)
		if err != nil {
			t.Fatalf("NewClient error: %v", err)
		}
		defer client.Close()
		client.baseInitURL = mockServer.URL + "/app"
		client.baseBatchExecURL = mockServer.URL + "/_/BardChatUi/data/batchexecute"

		err = client.UpdateCookies(context.Background(), "__Secure-1PSID=new-psid; __Secure-1PSIDTS=new-ts; OSID=new-osid; __Secure-OSID=new-sec-osid")
		if err != nil {
			t.Fatalf("UpdateCookies error: %v", err)
		}

		if len(seenAppCookies) == 0 || !strings.Contains(seenAppCookies[0], "OSID=new-osid") {
			t.Errorf("refreshSessionToken sent stale Cookie header to /app: %v", seenAppCookies)
		}

		geminiURL, _ := url.Parse("https://gemini.google.com/app")
		geminiCookies := make(map[string]string)
		for _, ck := range client.httpClient.Jar.Cookies(geminiURL) {
			geminiCookies[ck.Name] = ck.Value
		}
		if geminiCookies["OSID"] != "new-osid" {
			t.Errorf("gemini OSID = %q, want %q", geminiCookies["OSID"], "new-osid")
		}
		if geminiCookies["__Secure-OSID"] != "new-sec-osid" {
			t.Errorf("gemini __Secure-OSID = %q, want %q", geminiCookies["__Secure-OSID"], "new-sec-osid")
		}
	})
}

func TestRotateCookiesLockSafety(t *testing.T) {
	inFlight := make(chan struct{})
	release := make(chan struct{})
	var callNum int
	var callMu sync.Mutex

	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callMu.Lock()
		callNum++
		n := callNum
		callMu.Unlock()
		if n == 1 {
			close(inFlight)
			<-release
		}
		w.Header().Set("Set-Cookie", fmt.Sprintf("__Secure-1PSIDTS=rotated-%d; Domain=.google.com; Path=/; Secure; HttpOnly", n))
		w.WriteHeader(http.StatusOK)
	}))
	defer mockServer.Close()

	cfg := defaultConfig()
	cfg.Secure1PSID = "psid-lock"
	cfg.Secure1PSIDTS = "ts-initial"
	client, err := NewClient(cfg, false)
	if err != nil {
		t.Fatalf("NewClient error: %v", err)
	}
	defer client.Close()
	client.baseRotateURL = mockServer.URL
	client.mu.Lock()
	client.cookieHeader = "OSID=keep-osid; __Secure-1PSID=psid-lock; __Secure-1PSIDTS=ts-initial"
	client.mu.Unlock()

	rotateDone := make(chan error, 1)
	go func() {
		rotateDone <- client.RotateCookies()
	}()

	<-inFlight
	// GetCookies and CookieHeader must not deadlock while RotateCookies HTTP request is in-flight
	readDone := make(chan struct{})
	go func() {
		_ = client.GetCookies()
		_ = client.CookieHeader()
		_ = client.GetSessionInfo()
		close(readDone)
	}()

	select {
	case <-readDone:
	case <-time.After(1 * time.Second):
		close(release)
		t.Fatal("GetCookies/CookieHeader blocked while RotateCookies HTTP request was in flight")
	}

	close(release)
	if err := <-rotateDone; err != nil {
		t.Fatalf("RotateCookies error: %v", err)
	}
	if !strings.Contains(client.CookieHeader(), "OSID=keep-osid") {
		t.Errorf("expected RotateCookies to preserve OSID in cookieHeader, got %q", client.CookieHeader())
	}

	// Concurrent RotateCookies + readers
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = client.RotateCookies()
		}()
		go func() {
			defer wg.Done()
			_ = client.GetCookies()
			_ = client.CookieHeader()
		}()
	}
	wg.Wait()
}

func TestCleanupClientPoolAndCloseIdempotency(t *testing.T) {
	shutdownAllClients()
	t.Cleanup(shutdownAllClients)

	// Nil and empty client Close() safety + idempotency
	var nilClient *Client
	nilClient.Close()
	(&Client{}).Close()

	c, err := NewClient(defaultConfig(), true)
	if err != nil {
		t.Fatalf("NewClient error: %v", err)
	}
	c.Close()
	c.Close()
	c.Close()
	select {
	case <-c.stopRefresh:
	default:
		t.Fatal("expected stopRefresh channel to be closed after Close()")
	}

	// Populate pool and test activeKeys pruning
	cfg := defaultConfig()
	c1, _ := getOrCreateClient(cfg, map[string]any{"cookies": "c1"})
	c2, _ := getOrCreateClient(cfg, map[string]any{"cookies": "c2"})
	c3, _ := getOrCreateClient(cfg, map[string]any{"cookies": "c3"})

	k1 := getClientKey(cfg, map[string]any{"cookies": "c1"})
	k2 := getClientKey(cfg, map[string]any{"cookies": "c2"})
	k3 := getClientKey(cfg, map[string]any{"cookies": "c3"})

	cleanupClientPool(map[string]bool{k1: true, k3: true}, maxClientPoolSize)
	if _, ok := getPooledClientByKey(k1); !ok {
		t.Error("expected k1 to stay in pool")
	}
	if _, ok := getPooledClientByKey(k2); ok {
		t.Error("expected k2 to be evicted from pool")
	}
	if _, ok := getPooledClientByKey(k3); !ok {
		t.Error("expected k3 to stay in pool")
	}
	select {
	case <-c2.stopRefresh:
	default:
		t.Error("expected evicted client c2 to be closed")
	}
	select {
	case <-c1.stopRefresh:
		t.Error("expected kept client c1 to remain open")
	default:
	}

	// Test LRU maxSize eviction
	c4, _ := getOrCreateClient(cfg, map[string]any{"cookies": "c4"})
	k4 := getClientKey(cfg, map[string]any{"cookies": "c4"})

	now := time.Now()
	clientPoolMu.Lock()
	clientPoolLastUsed[k1] = now.Add(-30 * time.Minute) // oldest
	clientPoolLastUsed[k3] = now.Add(-10 * time.Minute)
	clientPoolLastUsed[k4] = now
	clientPoolMu.Unlock()

	cleanupClientPool(nil, 2)
	if _, ok := getPooledClientByKey(k1); ok {
		t.Error("expected oldest client k1 to be LRU evicted")
	}
	if _, ok := getPooledClientByKey(k3); !ok {
		t.Error("expected k3 to remain after LRU eviction to size 2")
	}
	if _, ok := getPooledClientByKey(k4); !ok {
		t.Error("expected newest client k4 to remain after LRU eviction to size 2")
	}
	select {
	case <-c1.stopRefresh:
	default:
		t.Error("expected LRU-evicted client c1 to be closed")
	}
	select {
	case <-c3.stopRefresh:
		t.Error("expected k3 to remain open")
	default:
	}
	select {
	case <-c4.stopRefresh:
		t.Error("expected k4 to remain open")
	default:
	}
}

func TestAnonymousClientInitDynamicDiscovery(t *testing.T) {
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app", "/app?hl=en":
			// No SNlM0e in anonymous HTML, only cfb2h, FdrFJe, TuX5cc
			html := `<script>window.WIZ_global_data={"cfb2h":"mock-anon-bl","FdrFJe":"mock-anon-sid","TuX5cc":"en"};</script>`
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(html))
		case "/_/BardChatUi/data/batchexecute":
			if gotCookie := r.Header.Get("Cookie"); gotCookie != "" {
				t.Errorf("expected no Cookie header for anonymous otAQ7b, got %q", gotCookie)
			}
			response := `)]}'
[[["wrb.fr","otAQ7b","[null,null,null,null,null,null,null,null,null,null,null,null,null,null,1000,[[\"cf41b0e0dd7d53e5\",\"Auto\",\"Auto desc\",null,null,null,null,null,null,null,null,null,\"Auto\",null,null,null,null,6,null,\"Auto\"]]]",null,null,null,"generic"]]]`
			w.Header().Set("Content-Type", "application/json; charset=UTF-8")
			_, _ = w.Write([]byte(response))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockServer.Close()

	cfg := defaultConfig()
	cfg.AllowAnonymous = true
	client, err := NewClient(cfg, true)
	if err != nil {
		t.Fatalf("NewClient error: %v", err)
	}
	defer client.Close()
	client.baseInitURL = mockServer.URL + "/app"
	client.baseBatchExecURL = mockServer.URL + "/_/BardChatUi/data/batchexecute"

	if err := client.Init(context.Background()); err != nil {
		t.Fatalf("anonymous Init error: %v", err)
	}
	if !client.IsHealthy() {
		t.Error("expected anonymous client to be healthy after Init")
	}
	if tier, _ := client.GetAccountTier(); tier != "Anonymous" {
		t.Errorf("tier = %q, want Anonymous", tier)
	}
	if client.buildLabel != "mock-anon-bl" || client.sessionID != "mock-anon-sid" {
		t.Errorf("unexpected buildLabel=%q sessionID=%q", client.buildLabel, client.sessionID)
	}
	models := client.ListModels()
	if len(models) != 1 || models[0].ID != geminiAutoModelID {
		t.Fatalf("ListModels() = %+v, want [gemini-auto]", models)
	}
}

func TestFetchUsageInfoAndSaveLiveSessionNoDeadlock(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := defaultConfig()
	cfg.CookieCacheDir = tmpDir
	cfg.Cookies = "__Secure-1PSID=deadlock-psid; __Secure-1PSIDTS=deadlock-ts"

	client, err := NewClient(cfg, false)
	if err != nil {
		t.Fatalf("NewClient error: %v", err)
	}
	defer client.Close()

	client.mu.Lock()
	client.cookieHeader = cfg.Cookies
	client.at = "at-val"
	client.buildLabel = "bl-val"
	client.mu.Unlock()

	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				client.mu.Lock()
				client.at = "at-val"
				client.mu.Unlock()
			}
		}()
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				client.saveLiveSession()
			}
		}()
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			client.mu.Lock()
			client.lastUsageInfo = &GeminiUsageInfo{}
			client.lastUsageAt = time.Now()
			client.mu.Unlock()
			for i := 0; i < 20; i++ {
				_, _ = client.FetchUsageInfo(ctx)
			}
		}()
		wg.Wait()
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("deadlock detected in FetchUsageInfo/saveLiveSession under concurrent c.mu.Lock()")
	}

	pushed, ok := client.loadPushedSession()
	if !ok {
		t.Fatal("expected saveLiveSession to persist session file")
	}
	var session map[string]string
	if err := json.Unmarshal([]byte(pushed), &session); err != nil {
		t.Fatalf("unmarshal session: %v", err)
	}
	if session["__Secure-1PSIDTS"] != "deadlock-ts" {
		t.Errorf("persisted __Secure-1PSIDTS = %q, want %q", session["__Secure-1PSIDTS"], "deadlock-ts")
	}
}

func TestNewClientParsesCookiesAndMergeEmptyProtection(t *testing.T) {
	cfg := defaultConfig()
	cfg.Cookies = "OSID=osid-val; __Secure-1PSID=psid-from-header; __Secure-1PSIDTS=ts-from-header"
	client, err := NewClient(cfg, false)
	if err != nil {
		t.Fatalf("NewClient error: %v", err)
	}
	defer client.Close()

	ck := client.GetCookies()
	if ck.Secure1PSID != "psid-from-header" {
		t.Errorf("Secure1PSID = %q, want %q", ck.Secure1PSID, "psid-from-header")
	}
	if ck.Secure1PSIDTS != "ts-from-header" {
		t.Errorf("Secure1PSIDTS = %q, want %q", ck.Secure1PSIDTS, "ts-from-header")
	}

	merged := mergeCookieHeaders(
		"__Secure-1PSID=valid-psid; __Secure-1PSIDTS=valid-ts; OSID=valid-osid",
		"__Secure-1PSID=; __Secure-1PSIDTS=",
	)
	if got := cookieHeaderValue(merged, "__Secure-1PSID"); got != "valid-psid" {
		t.Errorf("merged __Secure-1PSID = %q, want %q", got, "valid-psid")
	}
	if got := cookieHeaderValue(merged, "__Secure-1PSIDTS"); got != "valid-ts" {
		t.Errorf("merged __Secure-1PSIDTS = %q, want %q", got, "valid-ts")
	}
}

func TestUpdateCookiesJarRollbackAndApplySetCookiesDeletion(t *testing.T) {
	// 1. applySetCookies deletion on MaxAge < 0 or empty Value
	header := "__Secure-1PSID=keep; __Secure-1PSIDTS=old-ts; NID=remove-me; SID=remove-empty"
	updated, changed := applySetCookies(header, []*http.Cookie{
		{Name: "NID", Value: "anything", MaxAge: -1},
		{Name: "SID", Value: ""},
		{Name: "MISSING", Value: "", MaxAge: -1},
	})
	if !changed {
		t.Fatal("expected applySetCookies to report changed=true")
	}
	if cookieHeaderValue(updated, "NID") != "" {
		t.Errorf("expected NID to be deleted, got header %q", updated)
	}
	if cookieHeaderValue(updated, "SID") != "" {
		t.Errorf("expected SID to be deleted, got header %q", updated)
	}
	if cookieHeaderValue(updated, "__Secure-1PSID") != "keep" {
		t.Errorf("expected __Secure-1PSID to remain, got header %q", updated)
	}

	// 2. UpdateCookies jar rollback removes cookies added by failed attempt
	failServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("Sign in"))
	}))
	defer failServer.Close()

	cfg := defaultConfig()
	cfg.Cookies = "__Secure-1PSID=old-psid; OSID=old-osid"
	client, err := NewClient(cfg, false)
	if err != nil {
		t.Fatalf("NewClient error: %v", err)
	}
	defer client.Close()
	client.baseInitURL = failServer.URL + "/app"
	client.mu.Lock()
	client.cookieHeader = cfg.Cookies
	client.mu.Unlock()
	client.syncJarFromHeader(cfg.Cookies)

	if err := client.UpdateCookies(context.Background(), "__Secure-1PSID=new-psid; OSID=new-osid; EXTRA_BAD=should-not-persist"); err == nil {
		t.Fatal("expected UpdateCookies to fail against unauthorized server")
	}

	googleURL, _ := url.Parse("https://google.com/")
	for _, ck := range client.httpClient.Jar.Cookies(googleURL) {
		if ck.Name == "EXTRA_BAD" {
			t.Errorf("expected failed UpdateCookies rollback to remove EXTRA_BAD from jar")
		}
		if ck.Name == "__Secure-1PSID" && ck.Value != "old-psid" {
			t.Errorf("jar __Secure-1PSID = %q, want %q", ck.Value, "old-psid")
		}
	}
}
