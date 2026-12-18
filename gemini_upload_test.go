package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestExtractMimeTypeFromDataURL(t *testing.T) {
	tests := []struct {
		name     string
		header   string
		expected string
	}{
		{"PDF base64", "data:application/pdf;base64", "application/pdf"},
		{"PNG base64", "data:image/png;base64", "image/png"},
		{"JPEG no base64", "data:image/jpeg", "image/jpeg"},
		{"Text plain", "data:text/plain;base64", "text/plain"},
		{"CSV", "data:text/csv;base64", "text/csv"},
		{"Audio MP3", "data:audio/mp3;base64", "audio/mp3"},
		{"Video MP4", "data:video/mp4;base64", "video/mp4"},
		{"Custom type", "data:application/x-custom;base64", "application/x-custom"},
		{"No prefix", "image/png", ""},
		{"Empty", "", ""},
		{"With charset", "data:text/plain;charset=utf-8;base64", "text/plain"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := extractMimeTypeFromDataURL(tc.header)
			if result != tc.expected {
				t.Errorf("extractMimeTypeFromDataURL(%q) = %q, want %q", tc.header, result, tc.expected)
			}
		})
	}
}

func TestAddExtensionFromMimeType(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		mimeType string
		expected string
	}{
		{"PDF no ext", "doc", "application/pdf", "doc.pdf"},
		{"TXT no ext", "notes", "text/plain", "notes.txt"},
		{"CSV no ext", "data", "text/csv", "data.csv"},
		{"JSON no ext", "config", "application/json", "config.json"},
		{"MP3 no ext", "song", "audio/mpeg", "song.mp3"},
		{"WAV no ext", "audio", "audio/wav", "audio.wav"},
		{"MP4 no ext", "video", "video/mp4", "video.mp4"},
		{"PNG no ext", "img", "image/png", "img.png"},
		{"JPEG no ext", "photo", "image/jpeg", "photo.jpg"},
		{"WebP no ext", "pic", "image/webp", "pic.webp"},
		{"Already has ext", "file.pdf", "application/pdf", "file.pdf"},
		{"Already has ext 2", "image.png", "image/jpeg", "image.png"},
		{"Unknown type", "file", "application/x-unknown", "file"},
		{"Markdown", "readme", "text/markdown", "readme.md"},
		{"OGG audio", "sound", "audio/ogg", "sound.ogg"},
		{"M4A audio", "track", "audio/mp4", "track.m4a"},
		{"WebM video", "clip", "video/webm", "clip.webm"},
		{"MOV video", "movie", "video/quicktime", "movie.mov"},
		{"SVG image", "icon", "image/svg+xml", "icon.svg"},
		{"GIF image", "anim", "image/gif", "anim.gif"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := addExtensionFromMimeType(tc.input, tc.mimeType)
			if result != tc.expected {
				t.Errorf("addExtensionFromMimeType(%q, %q) = %q, want %q", tc.input, tc.mimeType, result, tc.expected)
			}
		})
	}
}

func TestExtractImageURLsFromMessages_DataURL_PDF(t *testing.T) {
	pdfContent := base64.StdEncoding.EncodeToString([]byte("%PDF-1.4 test pdf content"))
	msg := chatMessage{
		Content: json.RawMessage(`[{"type": "file", "file": {"file_data": "` + pdfContent + `", "mime_type": "application/pdf", "filename": "test.pdf"}}]`),
	}

	c := &Client{}
	files, err := c.extractImageURLsFromMessages(context.Background(), []chatMessage{msg})
	if err != nil {
		t.Fatalf("extractImageURLsFromMessages failed: %v", err)
	}

	if len(files) != 1 {
		t.Fatalf("expected 1 file, got %d", len(files))
	}

	if files[0].MimeType != "application/pdf" {
		t.Errorf("expected MimeType application/pdf, got %q", files[0].MimeType)
	}

	if files[0].Name != "test.pdf" {
		t.Errorf("expected Name test.pdf, got %q", files[0].Name)
	}
}

func TestExtractImageURLsFromMessages_DataURL_AudioVideo(t *testing.T) {
	tests := []struct {
		name     string
		mimeType string
		data     string
	}{
		{"audio/mp3", "audio/mp3", "audio data"},
		{"audio/wav", "audio/wav", "wav data"},
		{"video/mp4", "video/mp4", "video data"},
		{"text/csv", "text/csv", "csv,data\n1,2"},
		{"application/json", "application/json", `{"key": "value"}`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b64 := base64.StdEncoding.EncodeToString([]byte(tc.data))
			msg := chatMessage{
				Content: json.RawMessage(`[{"type": "file", "file": {"file_data": "` + b64 + `", "mime_type": "` + tc.mimeType + `", "filename": "test"}}]`),
			}

			c := &Client{}
			files, err := c.extractImageURLsFromMessages(context.Background(), []chatMessage{msg})
			if err != nil {
				t.Fatalf("extractImageURLsFromMessages failed: %v", err)
			}

			if len(files) != 1 {
				t.Fatalf("expected 1 file, got %d", len(files))
			}

			if files[0].MimeType != tc.mimeType {
				t.Errorf("expected MimeType %q, got %q", tc.mimeType, files[0].MimeType)
			}

			expectedExt := map[string]string{
				"audio/mp3":        ".mp3",
				"audio/wav":        ".wav",
				"video/mp4":        ".mp4",
				"text/csv":         ".csv",
				"application/json": ".json",
			}[tc.mimeType]
			if !strings.HasSuffix(files[0].Name, expectedExt) {
				t.Errorf("expected name to end with %q, got %q", expectedExt, files[0].Name)
			}
		})
	}
}

func TestExtractImageURLsFromMessages_AnthropicDocument(t *testing.T) {
	pdfContent := base64.StdEncoding.EncodeToString([]byte("%PDF-1.4 anthropic doc"))
	msg := chatMessage{
		Content: json.RawMessage(`[{"type": "document", "source": {"type": "base64", "media_type": "application/pdf", "data": "` + pdfContent + `"}}]`),
	}

	c := &Client{}
	files, err := c.extractImageURLsFromMessages(context.Background(), []chatMessage{msg})
	if err != nil {
		t.Fatalf("extractImageURLsFromMessages failed: %v", err)
	}

	if len(files) != 1 {
		t.Fatalf("expected 1 file, got %d", len(files))
	}

	if files[0].MimeType != "application/pdf" {
		t.Errorf("expected MimeType application/pdf, got %q", files[0].MimeType)
	}

	if !strings.HasSuffix(files[0].Name, ".pdf") {
		t.Errorf("expected name to end with .pdf, got %q", files[0].Name)
	}
}

func TestExtractImageURLsFromMessages_OpenAIInputFile(t *testing.T) {
	txtContent := base64.StdEncoding.EncodeToString([]byte("hello world text file"))
	msg := chatMessage{
		Content: json.RawMessage(`[{"type": "input_file", "file": {"file_data": "` + txtContent + `", "mime_type": "text/plain", "filename": "notes.txt"}}]`),
	}

	c := &Client{}
	files, err := c.extractImageURLsFromMessages(context.Background(), []chatMessage{msg})
	if err != nil {
		t.Fatalf("extractImageURLsFromMessages failed: %v", err)
	}

	if len(files) != 1 {
		t.Fatalf("expected 1 file, got %d", len(files))
	}

	if files[0].MimeType != "text/plain" {
		t.Errorf("expected MimeType text/plain, got %q", files[0].MimeType)
	}

	if files[0].Name != "notes.txt" {
		t.Errorf("expected Name notes.txt, got %q", files[0].Name)
	}
}

func TestExtractImageURLsFromMessages_InlineData(t *testing.T) {
	pngContent := base64.StdEncoding.EncodeToString([]byte("fake png data"))
	msg := chatMessage{
		Content: json.RawMessage(`[{"type": "image", "inlineData": {"mimeType": "image/png", "data": "` + pngContent + `"}}]`),
	}

	c := &Client{}
	files, err := c.extractImageURLsFromMessages(context.Background(), []chatMessage{msg})
	if err != nil {
		t.Fatalf("extractImageURLsFromMessages failed: %v", err)
	}

	if len(files) != 1 {
		t.Fatalf("expected 1 file, got %d", len(files))
	}

	if files[0].MimeType != "image/png" {
		t.Errorf("expected MimeType image/png, got %q", files[0].MimeType)
	}
}

func TestExtractImageURLsFromMessages_InlineDataSnakeCase(t *testing.T) {
	pngContent := base64.StdEncoding.EncodeToString([]byte("fake png data"))
	msg := chatMessage{
		Content: json.RawMessage(`[{"type": "image", "inline_data": {"mime_type": "image/png", "data": "` + pngContent + `"}}]`),
	}

	c := &Client{}
	files, err := c.extractImageURLsFromMessages(context.Background(), []chatMessage{msg})
	if err != nil {
		t.Fatalf("extractImageURLsFromMessages failed: %v", err)
	}

	if len(files) != 1 {
		t.Fatalf("expected 1 file, got %d", len(files))
	}

	if files[0].MimeType != "image/png" {
		t.Errorf("expected MimeType image/png, got %q", files[0].MimeType)
	}
}

// mockUploadServer creates a test server that mimics the Gemini resumable upload protocol.
// It returns the uploaded body content as the file ID for deterministic order verification.
func mockUploadServer(t *testing.T, delayFn func(fileIdx int) time.Duration) *httptest.Server {
	var mu sync.Mutex
	startCounter := 0
	// Map from upload index to the expected payload (from start request body)
	uploadPayloads := make(map[int]string)

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Extract file index from URL path for finalize requests
		fileIdx := -1
		if strings.HasPrefix(r.URL.Path, "/upload/") {
			parts := strings.Split(r.URL.Path, "/upload/")
			if len(parts) > 1 {
				fmt.Sscanf(parts[1], "%d", &fileIdx)
			}
		}

		// Use the request's host for the upload URL to pass validateUploadURL checks
		uploadHost := r.Host

		switch r.Method {
		case http.MethodOptions:
			// Preflight for start or upload URL
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-Goog-Upload-Command, X-Goog-Upload-Offset, X-Goog-Upload-Header-Content-Length")
			w.WriteHeader(http.StatusOK)

		case http.MethodPost:
			command := r.Header.Get("X-Goog-Upload-Command")

			if command == "start" {
				// Start upload - read body to get payload identifier
				body, _ := io.ReadAll(r.Body)
				r.Body.Close()
				// Body format: "File name: <filename>"
				bodyStr := string(body)

				mu.Lock()
				currentIdx := startCounter
				uploadPayloads[currentIdx] = bodyStr
				startCounter++
				mu.Unlock()

				w.Header().Set("X-Goog-Upload-Url", fmt.Sprintf("http://%s/upload/%d", uploadHost, currentIdx))
				w.WriteHeader(http.StatusOK)
			} else if strings.Contains(command, "upload") {
				// Finalize upload - read body and return it as file ID
				if fileIdx >= 0 {
					// Simulate variable latency
					if delayFn != nil {
						time.Sleep(delayFn(fileIdx))
					}

					body, _ := io.ReadAll(r.Body)
					r.Body.Close()
					bodyStr := string(body)

					// Return the uploaded content as the file ID for deterministic verification
					w.Header().Set("Content-Type", "text/plain")
					w.WriteHeader(http.StatusOK)
					fmt.Fprint(w, bodyStr)
				} else {
					w.WriteHeader(http.StatusBadRequest)
				}
			} else {
				w.WriteHeader(http.StatusBadRequest)
			}

		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
}

func TestUploadRequestFiles_ParallelOrderPreserved(t *testing.T) {
	// Create mock server with variable delay (file-0 is slowest)
	server := mockUploadServer(t, func(fileIdx int) time.Duration {
		if fileIdx == 0 {
			return 50 * time.Millisecond
		}
		return 10 * time.Millisecond
	})
	defer server.Close()

	c := &Client{
		baseUploadURL: server.URL,
		httpClient:    server.Client(),
		maxRetries:    1,
	}

	// Use distinct payloads so we can verify order regardless of goroutine scheduling
	files := []uploadInput{
		{Name: "file-0", MimeType: "text/plain", Data: []byte("payload-0")},
		{Name: "file-1", MimeType: "text/plain", Data: []byte("payload-1")},
		{Name: "file-2", MimeType: "text/plain", Data: []byte("payload-2")},
		{Name: "file-3", MimeType: "text/plain", Data: []byte("payload-3")},
		{Name: "file-4", MimeType: "text/plain", Data: []byte("payload-4")},
	}

	results, err := c.uploadRequestFiles(context.Background(), files, "")
	if err != nil {
		t.Fatalf("uploadRequestFiles failed: %v", err)
	}

	if len(results) != 5 {
		t.Fatalf("expected 5 results, got %d", len(results))
	}

	// Verify order is preserved: results[i] should have ID matching payload-i
	for i, r := range results {
		expectedPayload := fmt.Sprintf("payload-%d", i)
		if r.ID != expectedPayload {
			t.Errorf("results[%d].ID = %q, want %q (order not preserved)", i, r.ID, expectedPayload)
		}
		// Also verify Name is preserved
		expectedName := fmt.Sprintf("file-%d", i)
		if r.Name != expectedName {
			t.Errorf("results[%d].Name = %q, want %q", i, r.Name, expectedName)
		}
	}
}

func TestUploadRequestFiles_SingleFile(t *testing.T) {
	server := mockUploadServer(t, nil)
	defer server.Close()

	c := &Client{
		baseUploadURL: server.URL,
		httpClient:    server.Client(),
		maxRetries:    1,
	}

	files := []uploadInput{
		{Name: "single.txt", MimeType: "text/plain", Data: []byte("payload-single")},
	}

	results, err := c.uploadRequestFiles(context.Background(), files, "")
	if err != nil {
		t.Fatalf("uploadRequestFiles failed: %v", err)
	}

	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(results))
	}

	if results[0].Name != "single.txt" {
		t.Errorf("expected Name single.txt, got %q", results[0].Name)
	}
	expectedPayload := "payload-single"
	if results[0].ID != expectedPayload {
		t.Errorf("expected ID %q, got %q", expectedPayload, results[0].ID)
	}
}

func TestUploadRequestFiles_EmptyList(t *testing.T) {
	c := &Client{}

	results, err := c.uploadRequestFiles(context.Background(), []uploadInput{}, "")
	if err != nil {
		t.Fatalf("uploadRequestFiles failed: %v", err)
	}

	if results != nil {
		t.Errorf("expected nil for empty list, got %v", results)
	}
}

func TestUploadRequestFiles_ErrorPropagation(t *testing.T) {
	// Server that fails on the second file (index 1)
	var mu sync.Mutex
	startCounter := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Extract file index from URL path for finalize requests
		fileIdx := -1
		if strings.HasPrefix(r.URL.Path, "/upload/") {
			parts := strings.Split(r.URL.Path, "/upload/")
			if len(parts) > 1 {
				fmt.Sscanf(parts[1], "%d", &fileIdx)
			}
		}

		// Use the request's host for the upload URL to pass validateUploadURL checks
		uploadHost := r.Host

		switch r.Method {
		case http.MethodOptions:
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-Goog-Upload-Command, X-Goog-Upload-Offset, X-Goog-Upload-Header-Content-Length")
			w.WriteHeader(http.StatusOK)

		case http.MethodPost:
			command := r.Header.Get("X-Goog-Upload-Command")

			if command == "start" {
				mu.Lock()
				currentIdx := startCounter
				startCounter++
				mu.Unlock()
				w.Header().Set("X-Goog-Upload-Url", fmt.Sprintf("http://%s/upload/%d", uploadHost, currentIdx))
				w.WriteHeader(http.StatusOK)
			} else if strings.Contains(command, "upload") {
				// Fail on file index 1
				if fileIdx == 1 {
					w.WriteHeader(http.StatusInternalServerError)
					fmt.Fprint(w, "upload failed")
					return
				}
				if fileIdx >= 0 {
					// Read body and return it as file ID (matching mockUploadServer behavior)
					body, _ := io.ReadAll(r.Body)
					r.Body.Close()
					bodyStr := string(body)

					w.Header().Set("Content-Type", "text/plain")
					w.WriteHeader(http.StatusOK)
					fmt.Fprint(w, bodyStr)
				} else {
					w.WriteHeader(http.StatusBadRequest)
				}
			} else {
				w.WriteHeader(http.StatusBadRequest)
			}

		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()

	c := &Client{
		baseUploadURL: server.URL,
		httpClient:    server.Client(),
		maxRetries:    1,
	}

	files := []uploadInput{
		{Name: "file-0", MimeType: "text/plain", Data: []byte("payload-0")},
		{Name: "file-1", MimeType: "text/plain", Data: []byte("payload-1")},
		{Name: "file-2", MimeType: "text/plain", Data: []byte("payload-2")},
	}

	_, err := c.uploadRequestFiles(context.Background(), files, "")
	if err == nil {
		t.Fatal("expected error for failed upload")
	}

	if !strings.Contains(err.Error(), "upload failed") && !strings.Contains(err.Error(), "500") {
		t.Errorf("error should mention upload failure, got: %v", err)
	}
}

func TestUploadRequestFiles_RetryOnFailure(t *testing.T) {
	// Server that fails first finalize attempt, succeeds on retry
	// Use a single finalize counter since startCounter increments on retry
	var mu sync.Mutex
	startCounter := 0
	finalizeCount := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Extract file index from URL path for finalize requests
		fileIdx := -1
		if strings.HasPrefix(r.URL.Path, "/upload/") {
			parts := strings.Split(r.URL.Path, "/upload/")
			if len(parts) > 1 {
				fmt.Sscanf(parts[1], "%d", &fileIdx)
			}
		}

		// Use the request's host for the upload URL to pass validateUploadURL checks
		uploadHost := r.Host

		switch r.Method {
		case http.MethodOptions:
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-Goog-Upload-Command, X-Goog-Upload-Offset, X-Goog-Upload-Header-Content-Length")
			w.WriteHeader(http.StatusOK)

		case http.MethodPost:
			command := r.Header.Get("X-Goog-Upload-Command")

			if command == "start" {
				mu.Lock()
				currentIdx := startCounter
				startCounter++
				mu.Unlock()
				w.Header().Set("X-Goog-Upload-Url", fmt.Sprintf("http://%s/upload/%d", uploadHost, currentIdx))
				w.WriteHeader(http.StatusOK)
			} else if strings.Contains(command, "upload") {
				// Track finalize attempts globally (not per fileIdx since it changes on retry)
				mu.Lock()
				finalizeCount++
				currentAttempt := finalizeCount
				mu.Unlock()

				if fileIdx >= 0 {
					// Fail first finalize attempt, succeed on retry
					if currentAttempt == 1 {
						w.Header().Set("Retry-After", "0")
						w.WriteHeader(http.StatusTooManyRequests)
						fmt.Fprint(w, "rate limited")
						return
					}
					// Read body and return it as file ID (matching mockUploadServer behavior)
					body, _ := io.ReadAll(r.Body)
					r.Body.Close()
					bodyStr := string(body)

					w.Header().Set("Content-Type", "text/plain")
					w.WriteHeader(http.StatusOK)
					fmt.Fprint(w, bodyStr)
				} else {
					w.WriteHeader(http.StatusBadRequest)
				}
			} else {
				w.WriteHeader(http.StatusBadRequest)
			}

		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer server.Close()

	c := &Client{
		baseUploadURL: server.URL,
		httpClient:    server.Client(),
		maxRetries:    3,
	}

	// Use distinct payload for verification
	files := []uploadInput{
		{Name: "file-0", MimeType: "text/plain", Data: []byte("payload-0")},
	}

	results, err := c.uploadRequestFiles(context.Background(), files, "")
	if err != nil {
		t.Fatalf("uploadRequestFiles failed after retries: %v", err)
	}

	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(results))
	}

	// Verify the returned ID matches the uploaded payload
	expectedPayload := "payload-0"
	if results[0].ID != expectedPayload {
		t.Errorf("expected ID %q, got %q", expectedPayload, results[0].ID)
	}

	// Verify at least 2 finalize attempts (initial + retry)
	mu.Lock()
	attempts := finalizeCount
	mu.Unlock()
	if attempts < 2 {
		t.Errorf("expected at least 2 finalize attempts (initial + retry), got %d", attempts)
	}
}
