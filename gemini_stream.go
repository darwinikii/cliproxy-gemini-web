package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	errStreamStalled    = errors.New("gemini stream stalled")
	errGeminiErrorReply = errors.New("gemini replied with a canned error message")
)

type streamSignals struct {
	finished  bool
	sawAnswer bool
	bardErr   string
}

func scanFrames(data []byte, offset int, s *streamSignals) int {
	for {
		nl := bytes.IndexByte(data[offset:], '\n')
		if nl < 0 {
			return offset
		}
		inspectFrameLine(data[offset:offset+nl], s)
		offset += nl + 1
	}
}

func inspectFrameLine(raw []byte, s *streamSignals) {
	line := strings.TrimPrefix(strings.TrimSpace(string(raw)), ")]}'")
	if !strings.HasPrefix(line, "[") {
		return
	}
	var root []interface{}
	if err := json.Unmarshal([]byte(line), &root); err != nil {
		return
	}
	// Handle both formats:
	// 1. Single frame: ["tag", "id", "payload"]
	// 2. Array of frames: [["tag1", ...], ["tag2", ...]]
	var frames [][]interface{}
	if len(root) > 0 {
		if _, ok := root[0].([]interface{}); ok {
			// Format 2: array of frames
			for _, item := range root {
				if arr, ok := item.([]interface{}); ok {
					frames = append(frames, arr)
				}
			}
		} else {
			// Format 1: single frame
			frames = append(frames, root)
		}
	}
	for _, arr := range frames {
		if len(arr) == 0 {
			continue
		}
		if tag, _ := arr[0].(string); tag == "e" {
			s.finished = true
			continue
		}
		if errStr := extractBardError(arr); errStr != "" {
			s.bardErr = errStr
			continue
		}
		if len(arr) < 3 {
			continue
		}
		payloadStr, ok := arr[2].(string)
		if !ok {
			continue
		}
		var payload []interface{}
		if err := json.Unmarshal([]byte(payloadStr), &payload); err != nil {
			continue
		}
		if len(payload) > 4 {
			if candidates, ok := payload[4].([]interface{}); ok && len(candidates) > 0 {
				s.sawAnswer = true
			}
		}
		if len(payload) > 2 {
			if fields, ok := payload[2].(map[string]interface{}); ok {
				if _, ok := fields["7"]; ok {
					s.sawAnswer = true
				}
			}
		}
	}
}

func extractBardError(arr []interface{}) string {
	if len(arr) < 3 {
		return ""
	}
	// Check arr[2] - could be a string (payload) or a map (direct error info)
	var payload []interface{}
	switch v := arr[2].(type) {
	case string:
		_ = json.Unmarshal([]byte(v), &payload)
	case map[string]interface{}:
		// Direct error info in arr[2]
		payload = []interface{}{nil, nil, v}
	default:
		payload = nil
	}
	// Walk arr (especially arr[5]) recursively for "BardErrorInfo"
	var findError func(v interface{}) string
	findError = func(v interface{}) string {
		switch val := v.(type) {
		case string:
			if strings.Contains(val, "BardErrorInfo") {
				// Extract numeric code if present
				re := regexp.MustCompile(`BardErrorInfo\s*\[(\d+)\]`)
				if m := re.FindStringSubmatch(val); len(m) > 1 {
					return fmt.Sprintf("BardErrorInfo [%s]", m[1])
				}
				return "BardErrorInfo"
			}
		case []interface{}:
			for _, item := range val {
				if res := findError(item); res != "" {
					return res
				}
			}
		case map[string]interface{}:
			for _, item := range val {
				if res := findError(item); res != "" {
					return res
				}
			}
		}
		return ""
	}
	// Check all elements of arr recursively for "BardErrorInfo"
	for i := range arr {
		if res := findError(arr[i]); res != "" {
			return res
		}
	}
	// Handle numeric wrb.fr error arrays in arr[5], e.g. ["wrb.fr",null,null,null,null,[13]]
	if tag, _ := arr[0].(string); tag == "wrb.fr" && len(arr) > 5 {
		if errArr, ok := arr[5].([]interface{}); ok && len(errArr) > 0 {
			if code, ok := errArr[0].(float64); ok && code != 0 {
				return fmt.Sprintf("BardErrorInfo [%d]", int(code))
			}
		}
	}
	// Also check payload
	if len(payload) > 2 {
		if fields, ok := payload[2].(map[string]interface{}); ok {
			if errInfo, ok := fields["7"]; ok {
				if errArr, ok := errInfo.([]interface{}); ok && len(errArr) > 0 {
					if code, ok := errArr[0].(float64); ok && code != 0 {
						return fmt.Sprintf("BardErrorInfo [%d]", int(code))
					}
				}
			}
		}
	}
	return ""
}

func extractActualModelFromPayload(payload []interface{}) string {
	if len(payload) > 42 {
		if s, ok := payload[42].(string); ok {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func readGenerateStream(ctx context.Context, body io.ReadCloser, firstResponse, idle time.Duration, onChunk func(elapsed time.Duration, chunk []byte)) ([]byte, error) {
	type readResult struct {
		chunk []byte
		err   error
	}
	results := make(chan readResult)
	done := make(chan struct{})
	defer func() {
		close(done)
		_ = body.Close()
	}()

	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, err := body.Read(buf)
			var chunk []byte
			if n > 0 {
				chunk = append([]byte(nil), buf[:n]...)
			}
			select {
			case results <- readResult{chunk: chunk, err: err}:
			case <-done:
				return
			}
			if err != nil {
				return
			}
		}
	}()

	start := time.Now()
	var data []byte
	var signals streamSignals
	offset := 0
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		timeout := firstResponse
		if signals.sawAnswer {
			timeout = idle
		}
		var timerCh <-chan time.Time
		if timeout > 0 {
			if timer == nil {
				timer = time.NewTimer(timeout)
			} else {
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(timeout)
			}
			timerCh = timer.C
		}

		select {
		case r := <-results:
			if len(r.chunk) > 0 {
				data = append(data, r.chunk...)
				if onChunk != nil {
					onChunk(time.Since(start), r.chunk)
				}
				offset = scanFrames(data, offset, &signals)
				if signals.bardErr != "" {
					return data, &bardError{msg: signals.bardErr}
				}
				if signals.finished {
					return data, nil
				}
			}
			if r.err != nil {
				if errors.Is(r.err, io.EOF) {
					inspectFrameLine(data[offset:], &signals)
					if signals.bardErr != "" {
						return data, &bardError{msg: signals.bardErr}
					}
					return data, nil
				}
				return data, fmt.Errorf("failed to read generate response: %w", r.err)
			}
		case <-timerCh:
			phase := "before the answer started"
			if signals.sawAnswer {
				phase = "after the answer started"
			}
			return data, fmt.Errorf("%w: no data for %s %s", errStreamStalled, timeout, phase)
		case <-ctx.Done():
			return data, ctx.Err()
		}
	}
}

type bardError struct {
	msg string
}

func (e *bardError) Error() string { return e.msg }

func isErrorReply(text string, replies []string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	for _, r := range replies {
		if r = strings.TrimSpace(r); r != "" && strings.EqualFold(trimmed, r) {
			return true
		}
	}
	return false
}

func extractFailureReplyFlag(payload []interface{}) bool {
	if len(payload) <= 31 {
		return false
	}
	switch v := payload[31].(type) {
	case bool:
		return v
	case float64:
		return v == 1
	case int:
		return v == 1
	}
	return false
}

func extractReasoningLabel(payload []interface{}) string {
	if len(payload) < 3 {
		return ""
	}
	fields, ok := payload[2].(map[string]interface{})
	if !ok {
		return ""
	}
	field7, ok := fields["7"]
	if !ok {
		return ""
	}
	arr, ok := field7.([]interface{})
	if !ok || len(arr) < 6 {
		return ""
	}
	// Handle arr[5] being either []interface{} or string directly
	var field5 []interface{}
	switch v := arr[5].(type) {
	case []interface{}:
		field5 = v
	case string:
		// arr[5] is the reasoning label directly
		if v != "" {
			return strings.TrimSpace(v)
		}
		return ""
	default:
		return ""
	}
	if len(field5) == 0 {
		return ""
	}
	// parts[5][0] is a string (not []interface{})
	// Check parts[0] == "" and extract string from parts[5][0]
	var parts []interface{}
	switch v := field5[0].(type) {
	case []interface{}:
		parts = v
	case string:
		// field5[0] is a string directly - could be empty string (parts[0] == "") or the label itself
		if v != "" {
			// This is the reasoning label directly (field5[0] is the label)
			return strings.TrimSpace(v)
		}
		// field5[0] is empty string, treat field5 as the parts array
		parts = field5
	default:
		return ""
	}
	if len(parts) == 0 || (len(parts) > 0 && parts[0] != "") {
		return ""
	}
	// The reasoning label is at parts[5][0] as a string
	if len(parts) > 5 {
		// Handle direct string in parts[5]
		if s, ok := parts[5].(string); ok && s != "" {
			return strings.TrimSpace(s)
		}
		if labelParts, ok := parts[5].([]interface{}); ok && len(labelParts) > 0 {
			if label, ok := labelParts[0].(string); ok {
				return strings.TrimSpace(label)
			}
		}
	}
	// Fallback: join string elements from parts
	var labelParts []string
	for _, p := range parts {
		if s, ok := p.(string); ok && s != "" {
			labelParts = append(labelParts, s)
		}
	}
	if len(labelParts) == 0 {
		return ""
	}
	return strings.TrimSpace(strings.Join(labelParts, "\n"))
}

func extractTextFromPayload(payload []interface{}) (string, string) {
	// Handle payload[2]["7"] BEFORE requiring len(payload) >= 5
	if len(payload) > 2 {
		if fields, ok := payload[2].(map[string]interface{}); ok {
			if field7, ok := fields["7"]; ok {
				if arr, ok := field7.([]interface{}); ok && len(arr) > 0 {
					if field0, ok := arr[0].(string); ok && field0 != "" {
						// Still need to get fullText from payload[4] if available
						if len(payload) >= 5 {
							if candidates, ok := payload[4].([]interface{}); ok && len(candidates) > 0 {
								if firstCandidate, ok := candidates[0].([]interface{}); ok && len(firstCandidate) >= 2 {
									if textParts, ok := firstCandidate[1].([]interface{}); ok {
										var textBuilder strings.Builder
										for _, part := range textParts {
											if s, ok := part.(string); ok {
												textBuilder.WriteString(s)
											}
										}
										fullText := textBuilder.String()
										return field0, fullText
									}
								}
							}
						}
						return field0, ""
					}
				}
			}
		}
	}

	if len(payload) < 5 {
		return "", ""
	}
	candidates, ok := payload[4].([]interface{})
	if !ok || len(candidates) == 0 {
		return "", ""
	}
	firstCandidate, ok := candidates[0].([]interface{})
	if !ok || len(firstCandidate) < 2 {
		return "", ""
	}
	textParts, ok := firstCandidate[1].([]interface{})
	if !ok {
		return "", ""
	}
	var textBuilder strings.Builder
	for _, part := range textParts {
		if s, ok := part.(string); ok {
			textBuilder.WriteString(s)
		}
	}
	fullText := textBuilder.String()
	return fullText, fullText
}

func extractGeneratedImages(payload []interface{}) []map[string]any {
	if len(payload) < 5 {
		return nil
	}
	candidates, ok := payload[4].([]interface{})
	if !ok || len(candidates) == 0 {
		return nil
	}
	firstCandidate, ok := candidates[0].([]interface{})
	if !ok || len(firstCandidate) < 13 {
		return nil
	}
	images, ok := firstCandidate[12].([]interface{})
	if !ok {
		return nil
	}
	var result []map[string]any
	for _, img := range images {
		if imgArr, ok := img.([]interface{}); ok && len(imgArr) > 7 {
			// candidate[12][7][0] -> imageNode[0][3][3] (URL)
			if imageNode, ok := imgArr[7].([]interface{}); ok && len(imageNode) > 0 {
				if imgArr2, ok := imageNode[0].([]interface{}); ok && len(imgArr2) > 3 {
					if url, ok := imgArr2[3].(string); ok && url != "" {
						imgMap := map[string]any{"url": url}
						// title is at index 4
						if len(imgArr2) > 4 {
							if title, ok := imgArr2[4].(string); ok && title != "" {
								imgMap["title"] = title
							}
						}
						// alt is at index 5
						if len(imgArr2) > 5 {
							if alt, ok := imgArr2[5].(string); ok && alt != "" {
								imgMap["alt"] = alt
							}
						}
						result = append(result, imgMap)
					}
				}
			}
		}
	}
	return result
}

func collectGeneratedImageURLs(v any, seen map[string]bool, out *[]string) {
	switch val := v.(type) {
	case string:
		if strings.HasPrefix(val, "https://lh3.googleusercontent.com/gg/") ||
			strings.HasPrefix(val, "https://lh3.googleusercontent.com/rd-gg/") {
			if !seen[val] {
				seen[val] = true
				*out = append(*out, val)
			}
		}
	case []any:
		for _, item := range val {
			collectGeneratedImageURLs(item, seen, out)
		}
	}
}

func extractGeneratedImageURLs(payload []any) []string {
	if len(payload) < 5 {
		return nil
	}
	candidates, ok := payload[4].([]any)
	if !ok || len(candidates) == 0 {
		return nil
	}
	firstCandidate, ok := candidates[0].([]any)
	if !ok {
		return nil
	}
	seen := make(map[string]bool)
	var urls []string
	if len(firstCandidate) > 4 {
		collectGeneratedImageURLs(firstCandidate[4], seen, &urls)
	}
	if len(firstCandidate) > 12 {
		collectGeneratedImageURLs(firstCandidate[12], seen, &urls)
	}
	return urls
}

func appendGeneratedImagesMarkdown(text string, urls []string) string {
	if len(urls) == 0 {
		return text
	}
	var b strings.Builder
	b.WriteString(strings.TrimRight(text, "\r\n"))
	for _, u := range urls {
		if u == "" || strings.Contains(text, u) {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("![Generated Image](")
		b.WriteString(u)
		b.WriteByte(')')
	}
	return b.String()
}

func extractConversationMetadata(payload []interface{}) (cid, rid, rcid string) {
	// cid and rid from payload[1]
	if len(payload) >= 2 {
		if fields, ok := payload[1].([]interface{}); ok && len(fields) >= 2 {
			if v, ok := fields[0].(string); ok {
				cid = v
			}
			if v, ok := fields[1].(string); ok {
				rid = v
			}
		}
	}
	// rcid from firstCandidate[0]
	if len(payload) >= 5 {
		if candidates, ok := payload[4].([]interface{}); ok && len(candidates) > 0 {
			if firstCandidate, ok := candidates[0].([]interface{}); ok && len(firstCandidate) > 0 {
				if v, ok := firstCandidate[0].(string); ok {
					rcid = v
				}
			}
		}
	}
	return cid, rid, rcid
}

func extractUsageMetadata(payload []interface{}) map[string]int {
	// Recursively search for usageMetadata
	var findUsage func(v interface{}) map[string]int
	findUsage = func(v interface{}) map[string]int {
		switch val := v.(type) {
		case map[string]interface{}:
			if _, hasPrompt := val["promptTokenCount"]; hasPrompt {
				result := make(map[string]int)
				for k, v := range val {
					switch nv := v.(type) {
					case float64:
						result[k] = int(nv)
					case json.Number:
						if i, err := nv.Int64(); err == nil {
							result[k] = int(i)
						}
					case int:
						result[k] = nv
					case int64:
						result[k] = int(nv)
					}
				}
				// Map to OpenAI format
				if pt, ok := result["promptTokenCount"]; ok {
					result["prompt_tokens"] = pt
				}
				if ct, ok := result["candidatesTokenCount"]; ok {
					result["completion_tokens"] = ct
				}
				if tt, ok := result["totalTokenCount"]; ok {
					result["total_tokens"] = tt
				}
				return result
			}
			for _, v := range val {
				if res := findUsage(v); res != nil {
					return res
				}
			}
		case []interface{}:
			for _, v := range val {
				if res := findUsage(v); res != nil {
					return res
				}
			}
		}
		return nil
	}
	return findUsage(payload)
}

var (
	citationMarkerRe              = regexp.MustCompile(`[ \t]*\[cite:[ \t]*\d+(?:[ \t]*,[ \t]*\d+)*\]`)
	citeStartMarkerRe             = regexp.MustCompile(`[ \t]*\[cite_start\]`)
	codeFenceArtifactRe           = regexp.MustCompile("^([ \t]*```[^\\s?]*)\\?(?:code_reference|code_stdout)(?:&[A-Za-z0-9_.=&%~-]*)?[ \t\r]*$")
	cardContentURLRe              = regexp.MustCompile(`http://googleusercontent\.com/card_content/\d+`)
	ctrl94Re                      = regexp.MustCompile(`<ctrl94>thought`)
	ctrl95Re                      = regexp.MustCompile(`<ctrl95>`)
	webImageTagRe                 = regexp.MustCompile(`(?s)<Image\b[^>]*/>`)
	webFollowUpTagRe              = regexp.MustCompile(`(?s)<FollowUp\b[^>]*/>`)
	webElicitationsGroupRe        = regexp.MustCompile(`(?s)<ElicitationsGroup\b[^>]*>.*?</ElicitationsGroup>`)
	webElicitationsGroupPartialRe = regexp.MustCompile(`(?s)<ElicitationsGroup\b.*$`)
	webElicitationSelfClosingRe   = regexp.MustCompile(`(?s)<Elicitation\b[^>]*/>`)
	webElicitationBlockRe         = regexp.MustCompile(`(?s)<Elicitation\b(?:[^>]*[^/>])?>.*?</Elicitation>`)
	multiNewlineRe                = regexp.MustCompile("\n{3,}")
)

func cleanResponseText(text string) string {
	// Remove citation markers
	text = citationMarkerRe.ReplaceAllString(text, "")
	text = citeStartMarkerRe.ReplaceAllString(text, "")

	// Remove code fence artifacts
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if m := codeFenceArtifactRe.FindStringSubmatch(line); m != nil {
			if strings.HasSuffix(line, "\r") {
				lines[i] = m[1] + "\r"
			} else {
				lines[i] = m[1]
			}
		}
	}
	text = strings.Join(lines, "\n")

	// Remove card content URLs and Gemini Web UI custom tags
	text = cardContentURLRe.ReplaceAllString(text, "")
	text = webImageTagRe.ReplaceAllString(text, "")
	text = webFollowUpTagRe.ReplaceAllString(text, "")
	text = webElicitationsGroupRe.ReplaceAllString(text, "")
	text = webElicitationsGroupPartialRe.ReplaceAllString(text, "")
	text = webElicitationSelfClosingRe.ReplaceAllString(text, "")
	text = webElicitationBlockRe.ReplaceAllString(text, "")

	// Collapse excess blank lines left by removals (never collapse horizontal spaces / code indentation)
	text = multiNewlineRe.ReplaceAllString(text, "\n\n")

	// Strip auto-linked URLs
	text = stripAutoLinkedURLs(text)

	// Extract <ctrl94>thought...<ctrl95> thinking blocks
	// This is a fallback if reasoning wasn't extracted from frames
	if strings.Contains(text, "<ctrl94>") && strings.Contains(text, "<ctrl95>") {
		// The thinking extraction is handled in extractReasoningLabel
		// But we can clean up the markers here if needed
	}

	return strings.TrimSpace(text)
}

func stripAutoLinkedURLs(text string) string {
	if !strings.Contains(text, "](") {
		return text
	}
	var b strings.Builder
	last := 0
	for i := 0; i < len(text); i++ {
		if text[i] != '[' || (i > 0 && text[i-1] == '!') {
			continue
		}
		labelStart := i + 1
		if !hasHTTPPrefix(text[labelStart:]) {
			continue
		}
		closeBracket := -1
		for j := labelStart; j < len(text); j++ {
			ch := text[j]
			if ch == ']' {
				closeBracket = j
				break
			}
			if ch <= ' ' || ch == '[' || ch == '"' || hasJSONControlEscape(text, j) {
				break
			}
		}
		if closeBracket < 0 || closeBracket+1 >= len(text) || text[closeBracket+1] != '(' {
			continue
		}
		hrefStart := closeBracket + 2
		depth := 1
		closeParen := -1
		for j := hrefStart; j < len(text); j++ {
			ch := text[j]
			if ch <= ' ' || ch == '"' || hasJSONControlEscape(text, j) {
				break
			}
			switch ch {
			case '(':
				depth++
			case ')':
				depth--
				if depth == 0 {
					closeParen = j
				}
			}
			if closeParen >= 0 {
				break
			}
		}
		if closeParen < 0 {
			continue
		}
		label := text[labelStart:closeBracket]
		href := text[hrefStart:closeParen]
		if !isRedundantAutoLinkedURL(label, href) {
			continue
		}
		if b.Cap() == 0 {
			b.Grow(len(text))
		}
		b.WriteString(text[last:i])
		b.WriteString(label)
		last = closeParen + 1
		i = closeParen
	}
	if last == 0 {
		return text
	}
	b.WriteString(text[last:])
	return b.String()
}

func hasHTTPPrefix(s string) bool {
	return strings.HasPrefix(s, "https://") ||
		strings.HasPrefix(s, "http://") ||
		strings.HasPrefix(s, `https:\/\/`) ||
		strings.HasPrefix(s, `http:\/\/`)
}

func hasJSONControlEscape(s string, idx int) bool {
	if idx >= len(s) || s[idx] != '\\' {
		return false
	}
	return idx+1 >= len(s) || s[idx+1] != '/'
}

func isRedundantAutoLinkedURL(label, href string) bool {
	if !hasHTTPPrefix(label) || !hasHTTPPrefix(href) {
		return false
	}
	normLabel := strings.TrimSuffix(strings.ReplaceAll(label, `\/`, "/"), "/")
	normHref := strings.TrimSuffix(strings.ReplaceAll(href, `\/`, "/"), "/")
	return normLabel != "http:" && normLabel != "https:" && normLabel == normHref
}

// longestCommonPrefix returns the length of the longest common prefix of a and b,
// respecting UTF-8 rune boundaries (i.e., the result is a valid rune index).
func longestCommonPrefix(a, b string) int {
	minLen := len(a)
	if len(b) < minLen {
		minLen = len(b)
	}
	i := 0
	for i < minLen {
		r1, size1 := utf8.DecodeRuneInString(a[i:])
		r2, size2 := utf8.DecodeRuneInString(b[i:])
		if r1 != r2 || size1 != size2 {
			break
		}
		i += size1
	}
	return i
}

func buildGenerateInner(prompt string, uploadedFiles []uploadedFile, modelNumber int, language, requestID string, temporary bool) []interface{} {
	inner := make([]interface{}, 102)
	if len(uploadedFiles) > 0 {
		refs := make([]interface{}, len(uploadedFiles))
		for i, f := range uploadedFiles {
			refs[i] = []interface{}{[]interface{}{f.ID}, f.Name}
		}
		inner[0] = []interface{}{prompt, 0, nil, refs, nil, nil, 0}
	} else {
		inner[0] = []interface{}{prompt, 0, nil, nil, nil, nil, 0}
	}
	inner[1] = []interface{}{language}
	inner[2] = []interface{}{"", "", "", nil, nil, nil, nil, nil, nil, ""}
	inner[6] = []interface{}{1}
	inner[7] = 1
	inner[10] = 1
	inner[11] = 0
	inner[17] = []interface{}{[]interface{}{0}}
	inner[18] = 0
	inner[27] = 1
	inner[30] = []interface{}{4}
	if temporary {
		inner[41] = []interface{}{1}
		inner[45] = 1
	} else {
		inner[41] = []interface{}{2}
	}
	inner[53] = 0
	inner[59] = requestID
	inner[61] = []interface{}{}
	inner[68] = 1
	inner[79] = modelNumber
	return inner
}

func buildGeminiModelHeaders(model geminiModel, requestID, generationID string, thinkingLevel int) (map[string]string, error) {
	headers := make(map[string]string)

	// Always include x-goog-ext-525001261-jspb (both auth and anon paths)
	// Browser header uses FIXED 29-element array indices:
	// [0]=1 (version), [4]=modelFingerprint (null on regular), [6]=locale, [8]=capabilities,
	// [11]=capacity (CapacityField-1), [14]=modeNumber (auth), [15]=thinkingLevel (auth),
	// [16]=generationID, [17]=["buildLabel"], [27]=timezone, [28]=featureFlags
	var batchHeader []interface{}
	isAnon := model.CapacityField == 0

	headerSize := 29
	if model.CapacityField > headerSize {
		headerSize = model.CapacityField
	}
	batchHeader = make([]interface{}, headerSize)
	batchHeader[0] = 1
	batchHeader[4] = nil
	batchHeader[6] = model.Language
	if model.Language == "" {
		batchHeader[6] = "en"
	}
	batchHeader[7] = nil

	if isAnon {
		batchHeader[8] = []int{4, 33, 22, 6, 16, 19, 20, 38, 43}
		batchHeader[16] = generationID
		if model.BuildLabel != "" {
			batchHeader[17] = []string{model.BuildLabel}
		}
		if model.Timezone != "" {
			batchHeader[27] = model.Timezone
		}
		batchHeader[28] = []interface{}{1}
	} else {
		batchHeader[8] = []int{4, 33, 22, 5, 6, 8, 16, 19, 20, 38, 41}
		batchHeader[14] = model.ModelNumber
		batchHeader[15] = thinkingLevel
		batchHeader[16] = generationID
		if model.BuildLabel != "" {
			batchHeader[17] = []string{model.BuildLabel}
		}
		if model.Timezone != "" {
			batchHeader[27] = model.Timezone
		}
		batchHeader[28] = []interface{}{1, nil, nil, nil, 1}
		if model.CapacityField-1 >= 0 && model.CapacityField-1 < len(batchHeader) {
			batchHeader[model.CapacityField-1] = model.Capacity
		}
	}

	headerJSON, _ := json.Marshal(batchHeader)
	headers["x-goog-ext-525001261-jspb"] = string(headerJSON)

	headers["x-goog-ext-525005358-jspb"] = fmt.Sprintf("[\"%s\",1]", requestID)
	headers["x-goog-ext-73010989-jspb"] = "[0]"
	headers["x-goog-ext-73010990-jspb"] = "[0,0,0]"

	return headers, nil
}

func executeGeminiStream(ctx context.Context, client *Client, prompt string, model geminiModel, thinkingLevel int, metadata []interface{}, files []uploadedFile, temporary bool, extra map[int]int, onDelta func(contentDelta, reasoningDelta string)) (string, string, []map[string]any, map[string]int, string, string, string, string, error) {
	// Snapshot client state under lock to avoid data races
	client.mu.RLock()
	at := client.at
	language := client.language
	buildLabel := client.buildLabel
	sessionID := client.sessionID
	generationID := client.generationID
	firstResponseTimeout := client.firstResponseTimeout
	streamIdleTimeout := client.streamIdleTimeout
	authUser := client.authUser
	errorReplies := client.errorReplies
	client.mu.RUnlock()

	if language == "" {
		language = "en"
	}
	if len(errorReplies) == 0 {
		errorReplies = defaultErrorReplies
	}

	requestID := strings.ToUpper(generateUUID())
	inner := buildGenerateInner(prompt, files, model.ModelNumber, language, requestID, temporary)
	inner[80] = thinkingLevel
	if metadata != nil {
		inner[2] = metadata
	}
	// Apply extra fields from anonymous model resolution
	for k, v := range extra {
		if k >= 0 && k < len(inner) {
			inner[k] = v
		}
	}

	modelHeaders, err := buildGeminiModelHeaders(model, requestID, generationID, thinkingLevel)
	if err != nil {
		return "", "", nil, nil, "", "", "", "", err
	}

	// WAA token handling: The browser attaches WAA token in processSession WebChannel
	// protobuf field 1.8.5.1.4 (-bin param). The plugin uses StreamGenerate (batchexecute)
	// which does NOT carry a WAA token slot. Browser's StreamGenerate requests (batchexecute)
	// have no WAA token in -jspb or as a dedicated header.
	// If we ever implement processSession, attach WAA token there at field 1.8.5.1.4.
	// For now, no WAA token is sent with StreamGenerate (matching browser behavior).

	innerJSON, _ := json.Marshal(inner)
	outer := []interface{}{nil, string(innerJSON)}
	outerJSON, _ := json.Marshal(outer)

	formValues := url.Values{}
	formValues.Set("at", at)
	formValues.Set("f.req", string(outerJSON))
	formBody := formValues.Encode()

	queryValues := url.Values{}
	queryValues.Set("hl", language)
	queryValues.Set("_reqid", strconv.Itoa(rand.Intn(90000)+10000))
	queryValues.Set("rt", "c")
	if buildLabel != "" {
		queryValues.Set("bl", buildLabel)
	}
	if sessionID != "" {
		queryValues.Set("f.sid", sessionID)
	}
	baseURL := client.baseGenerateURL
	if baseURL == "" {
		baseURL = EndpointGenerate
	}
	generateURL := geminiAccountURL(baseURL, authUser) + "?" + queryValues.Encode()

	httpReq, err := http.NewRequestWithContext(ctx, "POST", generateURL, strings.NewReader(formBody))
	if err != nil {
		return "", "", nil, nil, "", "", "", "", fmt.Errorf("failed to build generate request: %w", err)
	}
	// Apply DefaultHeaders first (includes modern Sec-Ch-Ua*, Sec-Fetch-*, User-Agent, etc.)
	for name, value := range DefaultHeaders {
		httpReq.Header.Set(name, value)
	}
	// Override Content-Type for form POST
	httpReq.Header.Set("Content-Type", "application/x-www-form-urlencoded;charset=utf-8")
	// Apply model-specific headers
	for name, value := range modelHeaders {
		httpReq.Header.Set(name, value)
	}
	// NOTE: Do NOT set Cookie header manually - rely on the Jar which contains ALL cookies
	// (including __Secure-3PSID, SAPISID, APISID, NID, __Secure-OSID, etc.) from initial page loads.
	// The manual CookieHeader() only returns __Secure-1PSID and __Secure-1PSIDTS.

	timeout := client.httpClient.Timeout
	if timeout == 0 {
		timeout = 5 * time.Minute
	}
	plainClient := &http.Client{
		Transport: client.httpClient.Transport,
		Timeout:   timeout,
		Jar:       client.httpClient.Jar,
	}
	httpResp, err := plainClient.Do(httpReq)
	if err != nil {
		return "", "", nil, nil, "", "", "", "", err
	}
	defer httpResp.Body.Close()

	if httpResp.StatusCode != http.StatusOK {
		bodySnippet, _ := io.ReadAll(io.LimitReader(httpResp.Body, 512))
		return "", "", nil, nil, "", "", "", "", fmt.Errorf("generate failed with status: %d: %s", httpResp.StatusCode, string(bodySnippet))
	}

	var fullText strings.Builder
	var fullReasoning strings.Builder
	var lastRawText string
	var hadErrorReply bool
	var flaggedFailureReply bool
	var reasoningLabels []string
	var images []map[string]any
	var generatedImageURLs []string
	seenImageURLs := make(map[string]bool)
	var usage map[string]int
	var cid, rid, rcid string
	var actualModel string

	// Stream signals for tracking state across chunks
	var signals streamSignals

	// Line buffer for incremental parsing
	var lineBuf bytes.Buffer

	// processStreamLine parses a single raw line from the stream and updates all accumulated state.
	// It handles )]}' trimming, JSON unmarshaling, tag == "e", extractBardError, payloadStr,
	// extractReasoningLabel, payload[31] failure flag, extractTextFromPayload,
	// extractGeneratedImages, extractGeneratedImageURLs, extractConversationMetadata,
	// extractUsageMetadata, and extractActualModelFromPayload.
	processStreamLine := func(rawLine string) {
		line := strings.TrimPrefix(strings.TrimSpace(rawLine), ")]}'")
		if line == "" || !strings.HasPrefix(line, "[") {
			return
		}
		var root []interface{}
		if err := json.Unmarshal([]byte(line), &root); err != nil {
			return
		}
		for _, item := range root {
			arr, ok := item.([]interface{})
			if !ok || len(arr) == 0 {
				continue
			}
			if tag, _ := arr[0].(string); tag == "e" {
				signals.finished = true
				continue
			}
			if errStr := extractBardError(arr); errStr != "" {
				signals.bardErr = errStr
				continue
			}
			if len(arr) < 3 {
				continue
			}
			payloadStr, ok := arr[2].(string)
			if !ok {
				continue
			}
			var payload []interface{}
			if err := json.Unmarshal([]byte(payloadStr), &payload); err != nil {
				continue
			}

			if reasoningLabel := extractReasoningLabel(payload); reasoningLabel != "" {
				reasoningLabels = append(reasoningLabels, reasoningLabel)
				delta := reasoningLabel
				if len(reasoningLabels) > 1 {
					// Compute delta from previous
					prev := strings.Join(reasoningLabels[:len(reasoningLabels)-1], "\n")
					if strings.HasPrefix(reasoningLabel, prev) {
						delta = reasoningLabel[len(prev):]
					}
				}
				if delta != "" {
					onDelta("", delta)
				}
			}

			if len(payload) > 31 && payload[31] != nil {
				flaggedFailureReply = extractFailureReplyFlag(payload)
			} else {
				// Reset flaggedFailureReply if current frame doesn't have the failure flag
				flaggedFailureReply = false
			}

			if text, _ := extractTextFromPayload(payload); text != "" {
				cleaned := cleanResponseText(text)
				isErr := isErrorReply(cleaned, errorReplies)
				if isErr {
					hadErrorReply = true
				}

				// Compute delta from lastRawText (always accumulate for final response)
				var delta string
				if lastRawText == "" {
					// First text frame - emit full text
					delta = cleaned
				} else if strings.HasPrefix(cleaned, lastRawText) {
					// Normal case: text is growing
					delta = cleaned[len(lastRawText):]
				} else {
					// Replacement case: text changed (e.g., error replaced with actual response)
					// Use longest common prefix for partial overlaps, or full new text if completely different
					lcp := longestCommonPrefix(lastRawText, cleaned)
					if lcp > 0 && lcp < len(cleaned) {
						delta = cleaned[lcp:]
					} else if lcp == 0 {
						// Completely different text - treat as full replacement
						delta = cleaned
					}
				}

				// Update lastRawText whenever we have new text
				if delta != "" || cleaned != lastRawText {
					lastRawText = cleaned
				}

				// Emit delta only if not error reply and not flagged failure reply
				if !isErr && !flaggedFailureReply && delta != "" {
					onDelta(delta, "")
				}
			}

			if imgs := extractGeneratedImages(payload); len(imgs) > 0 {
				images = imgs
			}
			for _, u := range extractGeneratedImageURLs(payload) {
				if !seenImageURLs[u] {
					seenImageURLs[u] = true
					generatedImageURLs = append(generatedImageURLs, u)
				}
			}
			if c, r, rc := extractConversationMetadata(payload); c != "" || r != "" || rc != "" {
				if c != "" {
					cid = c
				}
				if r != "" {
					rid = r
				}
				if rc != "" {
					rcid = rc
				}
			}
			if u := extractUsageMetadata(payload); u != nil {
				usage = u
			}
			// Extract actual model from payload
			if m := extractActualModelFromPayload(payload); m != "" {
				actualModel = m
			}
		}
	}

	_, err = readGenerateStream(ctx, httpResp.Body, firstResponseTimeout, streamIdleTimeout, func(elapsed time.Duration, chunk []byte) {
		lineBuf.Write(chunk)
		for {
			line, err := lineBuf.ReadString('\n')
			if err != nil {
				// Incomplete line, put it back
				lineBuf.WriteString(line)
				break
			}
			processStreamLine(line)
			if signals.bardErr != "" {
				return
			}
		}
	})

	// Process any remaining incomplete line at EOF
	if lineBuf.Len() > 0 {
		processStreamLine(lineBuf.String())
	}

	// If Bard error was detected but no other error occurred, return it
	if err == nil && signals.bardErr != "" {
		return "", "", nil, nil, "", "", "", "", &bardError{msg: signals.bardErr}
	}

	if err != nil {
		return "", "", nil, nil, "", "", "", "", err
	}

	// Build final text and reasoning from accumulated data
	finalText := cleanResponseText(fullText.String())
	if finalText == "" {
		finalText = cleanResponseText(lastRawText)
	}
	if len(generatedImageURLs) > 0 {
		finalText = appendGeneratedImagesMarkdown(finalText, generatedImageURLs)
	}
	// Write accumulated reasoning labels
	if len(reasoningLabels) > 0 {
		fullReasoning.WriteString(strings.Join(reasoningLabels, "\n"))
	}
	finalReasoning := strings.TrimSpace(fullReasoning.String())

	if flaggedFailureReply || isErrorReply(finalText, errorReplies) || (finalText == "" && hadErrorReply) {
		return "", "", nil, nil, "", "", "", "", errGeminiErrorReply
	}

	return finalText, finalReasoning, images, usage, cid, rid, rcid, actualModel, nil
}

func executeGeminiNonStream(ctx context.Context, client *Client, prompt string, model geminiModel, thinkingLevel int, metadata []interface{}, files []uploadedFile, temporary bool, extra map[int]int) (string, string, []map[string]any, map[string]int, string, string, string, string, error) {
	// executeGeminiStream returns 9 values, capture and return all directly
	return executeGeminiStream(ctx, client, prompt, model, thinkingLevel, metadata, files, temporary, extra, func(contentDelta, reasoningDelta string) {
		// Accumulate in non-streaming mode - but we don't have the builders here
		// The streaming function already builds fullText/fullReasoning internally
		// We just need to capture the return values
	})
}
