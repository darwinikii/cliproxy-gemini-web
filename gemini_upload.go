package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type uploadedFile struct {
	ID   string
	Name string
}

type uploadHTTPError struct {
	status     int
	body       string
	retryAfter string
}

func (e *uploadHTTPError) Error() string {
	return fmt.Sprintf("upload failed with status %d: %s", e.status, e.body)
}

func (c *Client) uploadRequestFiles(ctx context.Context, files []uploadInput, cookieHdr string) ([]uploadedFile, error) {
	if len(files) == 0 {
		return nil, nil
	}

	// For single file, upload directly without goroutine overhead
	if len(files) == 1 {
		uploaded, err := c.uploadFile(ctx, files[0].Name, files[0].MimeType, files[0].Data, cookieHdr)
		if err != nil {
			return nil, err
		}
		return []uploadedFile{uploaded}, nil
	}

	// Parallel upload with semaphore (max 4 concurrent uploads) preserving order
	const maxConcurrent = 4
	sem := make(chan struct{}, maxConcurrent)
	results := make([]uploadedFile, len(files))
	errs := make([]error, len(files))
	var wg sync.WaitGroup

	for i, file := range files {
		wg.Add(1)
		sem <- struct{}{} // acquire semaphore
		go func(idx int, f uploadInput) {
			defer wg.Done()
			defer func() { <-sem }() // release semaphore

			uploaded, err := c.uploadFile(ctx, f.Name, f.MimeType, f.Data, cookieHdr)
			if err != nil {
				errs[idx] = err
				return
			}
			results[idx] = uploaded
		}(i, file)
	}

	wg.Wait()

	// Return first non-nil error if any upload failed
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}

	return results, nil
}

type uploadInput struct {
	Name     string
	MimeType string
	Data     []byte
}

func (c *Client) uploadFile(ctx context.Context, filename, mimeType string, data []byte, cookieHdr string) (uploadedFile, error) {
	return c.uploadFileTo(ctx, c.baseUploadURL, filename, mimeType, data, cookieHdr)
}

func (c *Client) uploadFileTo(ctx context.Context, endpoint, filename, mimeType string, data []byte, cookieHdr string) (uploadedFile, error) {
	client := *c.httpClient
	client.Timeout = uploadTimeout
	client.CheckRedirect = func(req *http.Request, _ []*http.Request) error {
		return validateUploadURL(req.URL.String(), endpoint)
	}

	maxAttempts := c.maxRetries
	if maxAttempts <= 0 {
		maxAttempts = 1
	}

	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		result, err := c.performResumableUpload(ctx, &client, endpoint, filename, mimeType, data, cookieHdr)
		if err == nil {
			return result, nil
		}
		lastErr = err
		if !isRetryableUploadError(err) || attempt == maxAttempts {
			break
		}
		delay := uploadRetryDelay(err, attempt)
		if err := waitForRetry(ctx, delay); err != nil {
			return uploadedFile{}, fmt.Errorf("upload %q canceled while waiting to retry: %w", filename, err)
		}
	}

	return uploadedFile{}, fmt.Errorf("upload %q failed after %d attempt(s): %w", filename, maxAttempts, lastErr)
}

func (c *Client) performResumableUpload(ctx context.Context, client *http.Client, endpoint, filename, mimeType string, data []byte, cookieHdr string) (uploadedFile, error) {
	headers := c.uploadHeaders(cookieHdr, len(data))
	resp, err := doUploadRequest(ctx, client, http.MethodOptions, endpoint, nil, headers)
	if err != nil {
		return uploadedFile{}, fmt.Errorf("prepare upload: %w", err)
	}
	resp.Body.Close()

	startHeaders := headers.Clone()
	startHeaders.Set("Size", strconv.Itoa(len(data)))
	startBody := strings.NewReader("File name: " + filename)
	resp, err = doUploadRequest(ctx, client, http.MethodPost, endpoint, startBody, startHeaders)
	if err != nil {
		return uploadedFile{}, fmt.Errorf("start upload: %w", err)
	}
	uploadURL := strings.TrimSpace(resp.Header.Get("X-Goog-Upload-Url"))
	resp.Body.Close()
	if uploadURL == "" {
		return uploadedFile{}, fmt.Errorf("start upload: Gemini did not return an upload URL")
	}
	if err := validateUploadURL(uploadURL, endpoint); err != nil {
		return uploadedFile{}, err
	}

	resp, err = doUploadRequest(ctx, client, http.MethodOptions, uploadURL, nil, startHeaders)
	if err != nil {
		return uploadedFile{}, fmt.Errorf("prepare upload URL: %w", err)
	}
	resp.Body.Close()

	finalHeaders := startHeaders.Clone()
	finalHeaders.Set("Content-Type", mimeType)
	finalHeaders.Set("X-Goog-Upload-Command", "upload, finalize")
	finalHeaders.Set("X-Goog-Upload-Offset", "0")
	resp, err = doUploadRequest(ctx, client, http.MethodPost, uploadURL, bytes.NewReader(data), finalHeaders)
	if err != nil {
		return uploadedFile{}, fmt.Errorf("finalize upload: %w", err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return uploadedFile{}, fmt.Errorf("read upload response: %w", err)
	}
	id := strings.TrimSpace(string(respBody))
	if id == "" {
		return uploadedFile{}, fmt.Errorf("upload returned empty file id")
	}
	return uploadedFile{ID: id, Name: filename}, nil
}

func (c *Client) uploadHeaders(cookieHdr string, size int) http.Header {
	headers := make(http.Header)
	headers.Set("Accept", "*/*")
	headers.Set("Authorization", uploadAuthorization)
	headers.Set("Content-Type", "application/x-www-form-urlencoded;charset=UTF-8")
	headers.Set("Origin", "https://gemini.google.com")
	headers.Set("Referer", "https://gemini.google.com/")
	headers.Set("Push-ID", c.pushIDOrDefault())
	headers.Set("X-Goog-Upload-Command", "start")
	headers.Set("X-Goog-Upload-Header-Content-Length", strconv.Itoa(size))
	headers.Set("X-Goog-Upload-Protocol", "resumable")
	headers.Set("X-Tenant-Id", "bard-storage")
	headers.Set("User-Agent", DefaultHeaders["User-Agent"])
	if cookieHdr != "" {
		headers.Set("Cookie", cookieHdr)
	}
	return headers
}

func doUploadRequest(ctx context.Context, client *http.Client, method, rawURL string, body io.Reader, headers http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, err
	}
	req.Header = headers.Clone()
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	defer resp.Body.Close()
	responseBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return nil, &uploadHTTPError{
		status:     resp.StatusCode,
		body:       strings.TrimSpace(string(responseBody)),
		retryAfter: resp.Header.Get("Retry-After"),
	}
}

func validateUploadURL(rawURL, endpoint string) error {
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" {
		return fmt.Errorf("Gemini returned an invalid upload URL")
	}
	base, err := url.Parse(endpoint)
	if err != nil || base.Hostname() == "" {
		return fmt.Errorf("invalid configured upload endpoint")
	}

	trustedHost := strings.EqualFold(u.Hostname(), base.Hostname())
	if strings.EqualFold(base.Scheme, "https") {
		if u.Scheme != "https" {
			return fmt.Errorf("Gemini returned an insecure upload URL")
		}
	} else if !strings.EqualFold(u.Scheme, base.Scheme) {
		return fmt.Errorf("Gemini returned an upload URL with an unexpected scheme")
	}
	if !trustedHost {
		return fmt.Errorf("Gemini returned an upload URL on an untrusted host")
	}
	return nil
}

func isRetryableUploadError(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var httpErr *uploadHTTPError
	if errors.As(err, &httpErr) {
		switch httpErr.status {
		case http.StatusRequestTimeout, http.StatusTooEarly, http.StatusTooManyRequests,
			http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		default:
			return false
		}
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

func uploadRetryDelay(err error, attempt int) time.Duration {
	var httpErr *uploadHTTPError
	if errors.As(err, &httpErr) {
		if seconds, parseErr := strconv.Atoi(strings.TrimSpace(httpErr.retryAfter)); parseErr == nil && seconds >= 0 {
			return minDuration(time.Duration(seconds)*time.Second, time.Minute)
		}
		if retryAt, parseErr := http.ParseTime(httpErr.retryAfter); parseErr == nil {
			return minDuration(maxDuration(time.Until(retryAt), 0), time.Minute)
		}
	}
	return minDuration(time.Duration(1<<uint(attempt-1))*time.Second, 30*time.Second)
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}

func maxDuration(a, b time.Duration) time.Duration {
	if a > b {
		return a
	}
	return b
}

func waitForRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func decodeBase64Data(value string) ([]byte, error) {
	cleaned := strings.TrimSpace(value)
	if data, err := base64.StdEncoding.DecodeString(cleaned); err == nil {
		return data, nil
	}
	if data, err := base64.RawStdEncoding.DecodeString(cleaned); err == nil {
		return data, nil
	}
	if data, err := base64.URLEncoding.DecodeString(cleaned); err == nil {
		return data, nil
	}
	return base64.RawURLEncoding.DecodeString(cleaned)
}

func (c *Client) extractImageURLsFromMessages(ctx context.Context, messages []chatMessage) ([]uploadInput, error) {
	var files []uploadInput
	for _, msg := range messages {
		var content []map[string]any
		if err := json.Unmarshal(msg.Content, &content); err != nil {
			continue
		}
		for _, block := range content {
			kind, _ := block["type"].(string)
			// Support image, file, document, and input_file block types
			if kind != "image_url" && kind != "input_image" && kind != "image" &&
				kind != "file" && kind != "input_file" && kind != "document" {
				continue
			}

			var (
				imgURL   string
				name     string
				mimeType string
				data     []byte
			)

			// Extract name if provided
			if n, ok := block["name"].(string); ok && n != "" {
				name = n
			}

			// Handle different block structures
			switch kind {
			case "image_url":
				if imgMap, ok := block["image_url"].(map[string]any); ok {
					imgURL, _ = imgMap["url"].(string)
				}
			case "input_image", "image":
				if srcMap, ok := block["source"].(map[string]any); ok {
					if b64Data, ok := srcMap["data"].(string); ok {
						mediaType, _ := srcMap["media_type"].(string)
						if mediaType == "" {
							mediaType = "image/png"
						}
						imgURL = fmt.Sprintf("data:%s;base64,%s", mediaType, b64Data)
					}
				} else if strURL, ok := block["url"].(string); ok {
					imgURL = strURL
				}
			case "file", "input_file":
				// OpenAI-style file block: file_data, filename, mime_type or file_url/url
				if fileMap, ok := block["file"].(map[string]any); ok {
					if b64Data, ok := fileMap["file_data"].(string); ok {
						mediaType, _ := fileMap["mime_type"].(string)
						if mediaType == "" {
							mediaType = "application/octet-stream"
						}
						imgURL = fmt.Sprintf("data:%s;base64,%s", mediaType, b64Data)
						if fn, ok := fileMap["filename"].(string); ok && fn != "" {
							name = fn
						}
					} else if fileURL, ok := fileMap["file_url"].(string); ok {
						imgURL = fileURL
						if fn, ok := fileMap["filename"].(string); ok && fn != "" {
							name = fn
						}
					} else if fileURL, ok := fileMap["url"].(string); ok {
						imgURL = fileURL
						if fn, ok := fileMap["filename"].(string); ok && fn != "" {
							name = fn
						}
					}
				} else if b64Data, ok := block["file_data"].(string); ok {
					mediaType, _ := block["mime_type"].(string)
					if mediaType == "" {
						mediaType = "application/octet-stream"
					}
					imgURL = fmt.Sprintf("data:%s;base64,%s", mediaType, b64Data)
					if fn, ok := block["filename"].(string); ok && fn != "" {
						name = fn
					}
				} else if fileURL, ok := block["file_url"].(string); ok {
					imgURL = fileURL
					if fn, ok := block["filename"].(string); ok && fn != "" {
						name = fn
					}
				} else if fileURL, ok := block["url"].(string); ok {
					imgURL = fileURL
					if fn, ok := block["filename"].(string); ok && fn != "" {
						name = fn
					}
				}
			case "document":
				// Anthropic-style document block
				if srcMap, ok := block["source"].(map[string]any); ok {
					if srcType, _ := srcMap["type"].(string); srcType == "base64" {
						if b64Data, ok := srcMap["data"].(string); ok {
							mediaType, _ := srcMap["media_type"].(string)
							if mediaType == "" {
								mediaType = "application/pdf"
							}
							imgURL = fmt.Sprintf("data:%s;base64,%s", mediaType, b64Data)
						}
					}
				} else if fileURL, ok := block["url"].(string); ok {
					imgURL = fileURL
				}
			}

			// Also check for inlineData / inline_data (Google GenAI style)
			if imgURL == "" {
				if inlineMap, ok := block["inlineData"].(map[string]any); ok {
					if b64Data, ok := inlineMap["data"].(string); ok {
						mediaType, _ := inlineMap["mimeType"].(string)
						if mediaType == "" {
							mediaType, _ = inlineMap["mime_type"].(string)
						}
						if mediaType == "" {
							mediaType = "application/octet-stream"
						}
						imgURL = fmt.Sprintf("data:%s;base64,%s", mediaType, b64Data)
					}
				} else if inlineMap, ok := block["inline_data"].(map[string]any); ok {
					if b64Data, ok := inlineMap["data"].(string); ok {
						mediaType, _ := inlineMap["mimeType"].(string)
						if mediaType == "" {
							mediaType, _ = inlineMap["mime_type"].(string)
						}
						if mediaType == "" {
							mediaType = "application/octet-stream"
						}
						imgURL = fmt.Sprintf("data:%s;base64,%s", mediaType, b64Data)
					}
				}
			}

			if imgURL == "" {
				continue
			}

			// Default name if not set
			if name == "" {
				name = "file"
			}

			// Process data URL or fetch from HTTP URL
			if strings.HasPrefix(imgURL, "data:") {
				commaIdx := strings.IndexByte(imgURL, ',')
				if commaIdx < 0 {
					return nil, fmt.Errorf("invalid data URL: missing comma")
				}
				header := imgURL[:commaIdx]
				encodedData := imgURL[commaIdx+1:]

				// Extract actual MIME type from data URL header (e.g., "data:application/pdf;base64")
				// header format: "data:<mime-type>;base64" or "data:<mime-type>"
				mimeType = extractMimeTypeFromDataURL(header)
				if mimeType == "" {
					mimeType = "application/octet-stream"
				}

				decoded, err := decodeBase64Data(encodedData)
				if err != nil {
					return nil, fmt.Errorf("failed to decode base64 data: %w", err)
				}
				data = decoded
			} else {
				// SSRF protection: validate URL before fetching
				parsedURL, err := url.Parse(imgURL)
				if err != nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") {
					return nil, fmt.Errorf("invalid file URL scheme: %s", imgURL)
				}
				// Resolve and check for private/loopback IPs
				ips, err := net.LookupIP(parsedURL.Hostname())
				if err != nil {
					return nil, fmt.Errorf("failed to resolve file URL host: %w", err)
				}
				for _, ip := range ips {
					if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
						return nil, fmt.Errorf("file URL resolves to private IP: %s", ip.String())
					}
				}

				// Use a dedicated client with redirect validation for external files
				fileClient := &http.Client{
					Transport: c.httpClient.Transport,
					Timeout:   30 * time.Second,
					CheckRedirect: func(req *http.Request, via []*http.Request) error {
						// For external file downloads: validate redirect count, scheme, and IP
						if len(via) >= 10 {
							return fmt.Errorf("too many redirects")
						}
						if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
							return fmt.Errorf("redirect to non-HTTP(S) scheme")
						}
						// Re-resolve and check IP on redirect
						ips, err := net.LookupIP(req.URL.Hostname())
						if err != nil {
							return fmt.Errorf("failed to resolve redirect host: %w", err)
						}
						for _, ip := range ips {
							if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
								return fmt.Errorf("redirect resolves to private IP: %s", ip.String())
							}
						}
						return nil
					},
				}

				req, err := http.NewRequestWithContext(ctx, "GET", imgURL, nil)
				if err != nil {
					return nil, fmt.Errorf("failed to create request: %w", err)
				}
				req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36")

				resp, err := fileClient.Do(req)
				if err != nil {
					return nil, fmt.Errorf("failed to fetch file URL: %w", err)
				}
				body := resp.Body
				if resp.StatusCode != http.StatusOK {
					body.Close()
					return nil, fmt.Errorf("failed to fetch file: HTTP %d", resp.StatusCode)
				}

				// Limit body size to 100 MiB (larger for documents/video/audio)
				limitedReader := io.LimitReader(body, 100*1024*1024)
				var readErr error
				data, readErr = io.ReadAll(limitedReader)
				body.Close()
				if readErr != nil {
					return nil, fmt.Errorf("failed to read file data: %w", readErr)
				}
				mimeType = resp.Header.Get("Content-Type")
				if mimeType == "" {
					mimeType = http.DetectContentType(data)
				}
				// Parse URL path for extension
				if parsedURL != nil {
					ext := mime.TypeByExtension(filepath.Ext(parsedURL.Path))
					if ext != "" {
						mimeType = ext
					}
				}
			}

			// If name has no extension, add one based on MIME type
			if filepath.Ext(name) == "" {
				name = addExtensionFromMimeType(name, mimeType)
			}

			files = append(files, uploadInput{
				Name:     name,
				MimeType: mimeType,
				Data:     data,
			})
		}
	}
	return files, nil
}

// extractMimeTypeFromDataURL extracts the MIME type from a data URL header.
// header format: "data:<mime-type>;base64" or "data:<mime-type>"
func extractMimeTypeFromDataURL(header string) string {
	// Remove "data:" prefix
	if !strings.HasPrefix(header, "data:") {
		return ""
	}
	mimePart := header[5:] // skip "data:"
	// Find the first ';' which separates MIME type from parameters (e.g., ";base64")
	if semiIdx := strings.IndexByte(mimePart, ';'); semiIdx >= 0 {
		mimePart = mimePart[:semiIdx]
	}
	return strings.TrimSpace(mimePart)
}

// addExtensionFromMimeType appends an appropriate file extension based on MIME type if name lacks one.
func addExtensionFromMimeType(name, mimeType string) string {
	if filepath.Ext(name) != "" {
		return name
	}
	// Explicit mapping for common MIME types (deterministic across OSes, avoids /etc/mime.types variations)
	switch mimeType {
	case "application/pdf":
		return name + ".pdf"
	case "text/plain":
		return name + ".txt"
	case "text/csv":
		return name + ".csv"
	case "text/markdown":
		return name + ".md"
	case "application/json":
		return name + ".json"
	case "audio/mpeg", "audio/mp3":
		return name + ".mp3"
	case "audio/wav", "audio/x-wav":
		return name + ".wav"
	case "audio/ogg":
		return name + ".ogg"
	case "audio/mp4", "audio/aac":
		return name + ".m4a"
	case "video/mp4":
		return name + ".mp4"
	case "video/webm":
		return name + ".webm"
	case "video/quicktime":
		return name + ".mov"
	case "image/png":
		return name + ".png"
	case "image/jpeg", "image/jpg":
		return name + ".jpg"
	case "image/webp":
		return name + ".webp"
	case "image/gif":
		return name + ".gif"
	case "image/svg+xml":
		return name + ".svg"
	}
	// Fallback to system mime.types
	exts, _ := mime.ExtensionsByType(mimeType)
	if len(exts) > 0 {
		return name + exts[0]
	}
	return name
}

func (c *Client) pushIDOrDefault() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.pushID != "" {
		return c.pushID
	}
	return defaultPushID
}
