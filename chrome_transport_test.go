package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

func TestChromeRoundTripperLoopbackAndProxy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok-loopback"))
	}))
	defer srv.Close()

	rt := newChromeRoundTripper(nil)
	if rt == nil {
		t.Fatal("newChromeRoundTripper(nil) returned nil")
	}

	client := &http.Client{Transport: rt}
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("GET loopback failed: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != "ok-loopback" {
		t.Errorf("unexpected loopback response: status=%d body=%q", resp.StatusCode, string(body))
	}

	for _, rawProxy := range []string{"http://127.0.0.1:8080", "socks5://127.0.0.1:1080"} {
		u, err := url.Parse(rawProxy)
		if err != nil {
			t.Fatalf("url.Parse(%q): %v", rawProxy, err)
		}
		if prt := newChromeRoundTripper(u); prt == nil {
			t.Errorf("newChromeRoundTripper(%q) returned nil", rawProxy)
		}
	}
}
