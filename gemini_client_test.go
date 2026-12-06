package main

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
[[["wrb.fr","otAQ7b","[[[1,2,3,null,null,null,null,null,null,null,null,null,null,null,null,1000,[[[\"gemini-1.5-pro\",\"Pro\",\"Gemini 1.5 Pro\",null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,3]]]],[[16,19],[106]]]]","generic"]]]`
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
	cfg.RefreshIntervalMinutes = 1440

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
[[["wrb.fr","otAQ7b","[[[1,2,3,null,null,null,null,null,null,null,null,null,null,null,null,1000,[[[\"gemini-1.5-pro\",\"Pro\",\"Gemini 1.5 Pro\",null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,3]]]],[[16,19],[106]]]]","generic"]]]`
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