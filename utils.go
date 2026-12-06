package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"time"
)

var DefaultHeaders = map[string]string{
	"Accept":                    "*/*",
	"Accept-Language":           "en-US,en;q=0.9",
	"Content-Type":              "application/x-www-form-urlencoded;charset=UTF-8",
	"Origin":                    "https://gemini.google.com",
	"Referer":                   "https://gemini.google.com/",
	"Sec-Ch-Ua":                 `"Not_A Brand";v="8", "Chromium";v="120", "Google Chrome";v="120"`,
	"Sec-Ch-Ua-Mobile":          "?0",
	"Sec-Ch-Ua-Platform":        `"Windows"`,
	"Sec-Fetch-Dest":            "empty",
	"Sec-Fetch-Mode":            "cors",
	"Sec-Fetch-Site":            "same-origin",
	"User-Agent":                "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36",
	"X-Same-Domain":             "1",
}

const (
	uploadAuthorization = "Basic c2F2ZXM6cyNMdGhlNmxzd2F2b0RsN3J1d1U="
)

func geminiSourcePath(authUser string) string {
	if authUser != "" {
		return fmt.Sprintf("/u/%s/", authUser)
	}
	return "/"
}

func geminiAccountURL(endpoint, authUser string) string {
	if authUser != "" {
		return strings.Replace(endpoint, "gemini.google.com", "gemini.google.com/u/"+authUser, 1)
	}
	return endpoint
}

func generateUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return hex.EncodeToString(b)
}

func generateShortID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func httpClientWithDefaults(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return nil
		},
	}
}