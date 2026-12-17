package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestScanFrames(t *testing.T) {
	data := []byte(`)]}'
["wrb.fr", "otAQ7b", "payload"]
["wrb.fr", "otAQ7b", "another"]
["e", "otAQ7b", "end"]
`)
	var signals streamSignals
	offset := scanFrames(data, 0, &signals)
	if offset != len(data) {
		t.Errorf("offset = %d, want %d", offset, len(data))
	}
	if !signals.finished {
		t.Error("expected finished signal")
	}
}

func TestInspectFrameLine(t *testing.T) {
	tests := []struct {
		name    string
		line    string
		wantErr bool
		check   func(*testing.T, *streamSignals)
	}{
		{
			name: "end frame",
			line: `["e", "otAQ7b", "end"]`,
			check: func(t *testing.T, s *streamSignals) {
				if !s.finished {
					t.Error("expected finished=true")
				}
			},
		},
		{
			name: "bard error",
			line: `[["wrb.fr","otAQ7b",null,null,null,["BardErrorInfo",123]]]`,
			check: func(t *testing.T, s *streamSignals) {
				if s.bardErr == "" {
					t.Error("expected bardErr to be set")
				}
			},
		},
		{
			name: "numeric wrb.fr error in arr[5]",
			line: `[["wrb.fr",null,null,null,null,[13]]]`,
			check: func(t *testing.T, s *streamSignals) {
				if s.bardErr != "BardErrorInfo [13]" {
					t.Errorf("bardErr = %q, want %q", s.bardErr, "BardErrorInfo [13]")
				}
			},
		},
		{
			name: "answer content",
			line: `["wrb.fr", "otAQ7b", "[null,null,null,null,[[\"rc_1\",[\"Hello\"]]]]"]`,
			check: func(t *testing.T, s *streamSignals) {
				if !s.sawAnswer {
					t.Error("expected sawAnswer=true")
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var signals streamSignals
			inspectFrameLine([]byte(tt.line), &signals)
			if tt.check != nil {
				tt.check(t, &signals)
			}
		})
	}
}

func TestExtractBardError(t *testing.T) {
	tests := []struct {
		name    string
		payload []interface{}
		wantErr string
	}{
		{
			name: "has error code in payload[2][7]",
			payload: []interface{}{
				nil,
				nil,
				map[string]interface{}{"7": []interface{}{float64(123)}},
			},
			wantErr: "BardErrorInfo [123]",
		},
		{
			name: "no error code (zero)",
			payload: []interface{}{
				nil,
				nil,
				map[string]interface{}{"7": []interface{}{float64(0)}},
			},
			wantErr: "",
		},
		{
			name: "no field 7",
			payload: []interface{}{
				nil,
				nil,
				map[string]interface{}{"other": "value"},
			},
			wantErr: "",
		},
		{
			name: "error in arr[5] string",
			payload: []interface{}{
				nil,
				nil,
				"",
				nil,
				nil,
				"BardErrorInfo [456]",
			},
			wantErr: "BardErrorInfo [456]",
		},
		{
			name: "numeric wrb.fr error in arr[5]",
			payload: []interface{}{
				"wrb.fr",
				nil,
				nil,
				nil,
				nil,
				[]interface{}{float64(13)},
			},
			wantErr: "BardErrorInfo [13]",
		},
		{
			name: "numeric wrb.fr zero in arr[5] should not trigger error",
			payload: []interface{}{
				"wrb.fr",
				nil,
				nil,
				nil,
				nil,
				[]interface{}{float64(0)},
			},
			wantErr: "",
		},
		{
			name: "non-numeric wrb.fr arr[5] string slice",
			payload: []interface{}{
				"wrb.fr",
				nil,
				nil,
				nil,
				nil,
				[]interface{}{"generic"},
			},
			wantErr: "",
		},
		{
			name: "non-numeric wrb.fr arr[5] nil element",
			payload: []interface{}{
				"wrb.fr",
				nil,
				nil,
				nil,
				nil,
				[]interface{}{nil},
			},
			wantErr: "",
		},
		{
			name: "non-numeric wrb.fr arr[5] empty slice",
			payload: []interface{}{
				"wrb.fr",
				nil,
				nil,
				nil,
				nil,
				[]interface{}{},
			},
			wantErr: "",
		},
		{
			name: "non-numeric wrb.fr arr[5] string",
			payload: []interface{}{
				"wrb.fr",
				nil,
				nil,
				nil,
				nil,
				"generic",
			},
			wantErr: "",
		},
		{
			name: "non-wrb.fr tag with numeric arr[5] should not trigger error",
			payload: []interface{}{
				"er",
				nil,
				nil,
				nil,
				nil,
				[]interface{}{float64(13)},
			},
			wantErr: "",
		},
		{
			name:    "short array under 3 elements",
			payload: []interface{}{"wrb.fr", nil},
			wantErr: "",
		},
		{
			name: "direct map error info in arr[2]",
			payload: []interface{}{
				"wrb.fr",
				nil,
				map[string]interface{}{"7": []interface{}{float64(42)}},
			},
			wantErr: "BardErrorInfo [42]",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := extractBardError(tt.payload)
			if err != tt.wantErr {
				t.Errorf("extractBardError = %q, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestExtractReasoningLabel(t *testing.T) {
	// Test case: parts[0] == "" and parts[5][0] contains the label
	payload := []interface{}{
		nil,
		nil,
		map[string]interface{}{
			"7": []interface{}{
				nil, nil, nil, nil, nil,
				[]interface{}{
					"", // parts[0] == ""
					nil, nil, nil, nil,
					[]interface{}{"Thinking step 1"}, // parts[5][0]
				},
			},
		},
	}
	label := extractReasoningLabel(payload)
	if label != "Thinking step 1" {
		t.Errorf("extractReasoningLabel = %q, want %q", label, "Thinking step 1")
	}

	// Test case: field5[0] is a string directly
	payload2 := []interface{}{
		nil,
		nil,
		map[string]interface{}{
			"7": []interface{}{
				nil, nil, nil, nil, nil,
				"Direct reasoning label",
			},
		},
	}
	label2 := extractReasoningLabel(payload2)
	if label2 != "Direct reasoning label" {
		t.Errorf("extractReasoningLabel (direct) = %q, want %q", label2, "Direct reasoning label")
	}
}

func TestExtractTextFromPayload(t *testing.T) {
	payload := []interface{}{
		nil, nil, nil, nil,
		[]interface{}{
			[]interface{}{nil, []interface{}{"Hello world"}},
		},
	}
	text, rawText := extractTextFromPayload(payload)
	if text != "Hello world" {
		t.Errorf("text = %q, want %q", text, "Hello world")
	}
	if rawText != "Hello world" {
		t.Errorf("rawText = %q, want %q", rawText, "Hello world")
	}
}

func TestExtractGeneratedImages(t *testing.T) {
	// Structure: payload[4][0][12][7][0][3][3] = URL
	// candidate[12][7][0] -> imageNode[0][3][3] (URL)
	payload := []interface{}{
		nil, nil, nil, nil,
		[]interface{}{ // candidates
			[]interface{}{ // firstCandidate
				nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
				[]interface{}{ // images = candidate[12]
					[]interface{}{ // img = images[0]
						nil, nil, nil, nil, nil, nil, nil,
						[]interface{}{ // imageNode = img[7]
							[]interface{}{ // imageNode[0]
								nil, nil, nil,
								"https://example.com/img1.png", // imageNode[0][3] = URL
								"Image Title",                  // imageNode[0][4] = title (optional)
							},
						},
					},
					[]interface{}{ // img = images[1]
						nil, nil, nil, nil, nil, nil, nil,
						[]interface{}{ // imageNode = img[7]
							[]interface{}{ // imageNode[0]
								nil, nil, nil,
								"https://example.com/img2.png", // imageNode[0][3] = URL
							},
						},
					},
				},
			},
		},
	}
	images := extractGeneratedImages(payload)
	if len(images) != 2 {
		t.Errorf("expected 2 images, got %d", len(images))
	}
	if images[0]["url"] != "https://example.com/img1.png" {
		t.Errorf("image1 url mismatch: %v", images[0]["url"])
	}
	if images[0]["title"] != "Image Title" {
		t.Errorf("image1 title mismatch: %v", images[0]["title"])
	}
	if images[1]["url"] != "https://example.com/img2.png" {
		t.Errorf("image2 url mismatch: %v", images[1]["url"])
	}
}

func TestExtractConversationMetadata(t *testing.T) {
	// Structure: payload[1] = [cid, rid], payload[4][0][0] = rcid
	payload := []interface{}{
		nil,
		[]interface{}{"cid123", "rid456"}, // payload[1] array
		nil, nil,
		[]interface{}{ // candidates
			[]interface{}{"rcid789"}, // firstCandidate[0] = rcid
		},
	}
	cid, rid, rcid := extractConversationMetadata(payload)
	if cid != "cid123" || rid != "rid456" || rcid != "rcid789" {
		t.Errorf("metadata mismatch: cid=%s, rid=%s, rcid=%s", cid, rid, rcid)
	}
}

func TestExtractUsageMetadata(t *testing.T) {
	// Usage metadata is nested, search recursively for promptTokenCount, candidatesTokenCount, totalTokenCount
	payload := []interface{}{
		nil, nil,
		map[string]interface{}{
			"4": map[string]interface{}{
				"promptTokenCount":     json.Number("10"),
				"candidatesTokenCount": json.Number("20"),
				"totalTokenCount":      json.Number("30"),
			},
		},
	}
	usage := extractUsageMetadata(payload)
	if usage == nil {
		t.Error("expected usage metadata")
		return
	}
	if usage["prompt_tokens"] != 10 || usage["completion_tokens"] != 20 || usage["total_tokens"] != 30 {
		t.Errorf("usage mismatch: %v", usage)
	}
}

func TestCleanResponseText(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "remove citation markers",
			input:    "Hello [cite: 1] world [cite: 2, 3]",
			expected: "Hello world",
		},
		{
			name:     "remove cite_start",
			input:    "Hello [cite_start] world",
			expected: "Hello world",
		},
		{
			name:     "remove code reference suffix",
			input:    "```python?code_reference&code_event_index=1\nprint('hi')\n```",
			expected: "```python\nprint('hi')\n```",
		},
		{
			name:     "remove code stdout suffix",
			input:    "```text?code_stdout&code_event_index=1\noutput\n```",
			expected: "```text\noutput\n```",
		},
		{
			name:     "strip auto-linked URLs",
			input:    "Check [https://example.com](https://example.com) for more",
			expected: "Check https://example.com for more",
		},
		{
			name:     "preserve named links",
			input:    "See [docs](https://example.com) for details",
			expected: "See [docs](https://example.com) for details",
		},
		{
			name:     "strip Gemini Web Image and FollowUp tags and collapse newlines",
			input:    "Intro paragraph.\n\n<Image src=\"https://example.com/a.png\" alt=\"chart\" />\n\n\n<FollowUp prompt=\"Tell me more\" />\n\n\nClosing line.",
			expected: "Intro paragraph.\n\nClosing line.",
		},
		{
			name:     "preserve 4-space and 8-space Python indentation verbatim",
			input:    "def foo():\n    if True:\n        return 1\n",
			expected: "def foo():\n    if True:\n        return 1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := cleanResponseText(tt.input)
			if result != tt.expected {
				t.Errorf("cleanResponseText(%q) = %q, want %q", tt.input, result, tt.expected)
			}
		})
	}
}

func TestIsErrorReply(t *testing.T) {
	replies := []string{
		"I seem to be encountering an error. Can I try something else for you?",
		"I encountered an error doing what you asked. Could you try again?",
		"Something went wrong. Please try again.",
	}

	tests := []struct {
		name     string
		text     string
		expected bool
	}{
		{"exact match", "I seem to be encountering an error. Can I try something else for you?", true},
		{"case insensitive", "I SEEM TO BE ENCOUNTERING AN ERROR. CAN I TRY SOMETHING ELSE FOR YOU?", true},
		{"whitespace trimmed", "  Something went wrong. Please try again.  ", true},
		{"truncated canned error prefix", "I encountered an error doing what you asked. Could", false},
		{"short prefix ignored", "I encountered", false},
		{"partial match", "I seem to be encountering an error but continuing.", false},
		{"empty", "", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isErrorReply(tt.text, replies)
			if result != tt.expected {
				t.Errorf("isErrorReply(%q) = %v, want %v", tt.text, result, tt.expected)
			}
		})
	}
}

func TestReadGenerateStream(t *testing.T) {
	mockData := `)]}'
["wrb.fr", "otAQ7b", "[[[\"text\",null,null,null,[[\"Hello\"]]]]]\n"
)]}'
["wrb.fr", "otAQ7b", "[[[\"text\",null,null,null,[[\"Hello world\"]]]]]\n"
)]}'
["e", "otAQ7b", "end"]
`

	body := io.NopCloser(bytes.NewReader([]byte(mockData)))
	ctx := context.Background()

	var chunks [][]byte
	_, err := readGenerateStream(ctx, body, 5*time.Second, 5*time.Second, func(elapsed time.Duration, chunk []byte) {
		chunks = append(chunks, chunk)
	})
	if err != nil {
		t.Errorf("readGenerateStream error: %v", err)
	}
	if len(chunks) == 0 {
		t.Error("expected chunks to be received")
	}
}

func TestReadGenerateStreamTimeout(t *testing.T) {
	// Create a reader that blocks (never returns data, never returns EOF)
	blocked := make(chan struct{})
	body := io.NopCloser(&blockingReader{blocked: blocked})
	ctx := context.Background()

	_, err := readGenerateStream(ctx, body, 10*time.Millisecond, 5*time.Second, nil)
	if err == nil {
		t.Error("expected timeout error")
	}
	if !errors.Is(err, errStreamStalled) && !strings.Contains(err.Error(), "no data for") {
		t.Errorf("expected stream stalled error, got: %v", err)
	}
}

type blockingReader struct {
	blocked chan struct{}
}

func (b *blockingReader) Read(p []byte) (n int, err error) {
	<-b.blocked // block forever
	return 0, io.EOF
}

func TestReadGenerateStreamBardError(t *testing.T) {
	// Use the same format as TestReadGenerateStream: 3-element frame with payload string
	// Payload structure: [null, null, {"7": [errorCode]}]
	mockData := `)]}'
["wrb.fr", "otAQ7b", "[null,null,{\"7\":[456]}]"]
)]}'
["e", "otAQ7b", "end"]
`

	body := io.NopCloser(bytes.NewReader([]byte(mockData)))
	ctx := context.Background()

	_, err := readGenerateStream(ctx, body, 5*time.Second, 5*time.Second, nil)
	if err == nil {
		t.Fatalf("expected bard error, got nil")
	}
	var bardErr *bardError
	if !errors.As(err, &bardErr) {
		t.Errorf("expected bardError, got: %v", err)
	}
	if !strings.Contains(bardErr.msg, "456") {
		t.Errorf("bard error message mismatch: %s", bardErr.msg)
	}
}

func TestBuildGenerateInner(t *testing.T) {
	inner := buildGenerateInner("test prompt", nil, 1, "en", "req-123", false)
	if inner == nil {
		t.Error("inner should not be nil")
	}
	if len(inner) != 102 {
		t.Errorf("inner length = %d, want 102", len(inner))
	}
	if inner[0] == nil {
		t.Error("inner[0] should not be nil")
	}
	if inner[1] == nil {
		t.Error("inner[1] should not be nil")
	}
	if inner[59] != "req-123" {
		t.Errorf("inner[59] = %v, want req-123", inner[59])
	}
	if inner[79] != 1 {
		t.Errorf("inner[79] = %v, want 1", inner[79])
	}

	innerTemp := buildGenerateInner("test prompt", nil, 1, "en", "req-123", true)
	if innerTemp[45] != 1 {
		t.Error("inner[45] should be 1 for temporary chat")
	}
	if innerTemp[41] == nil || len(innerTemp[41].([]interface{})) == 0 || innerTemp[41].([]interface{})[0] != 1 {
		t.Error("inner[41] should be [1] for temporary chat")
	}
}

func TestBuildGeminiModelHeaders(t *testing.T) {
	model := geminiModel{
		ModelNumber:   1,
		Capacity:      1,
		CapacityField: 12,
	}
	headers, err := buildGeminiModelHeaders(model, "req-123", "gen-456", 4)
	if err != nil {
		t.Errorf("buildGeminiModelHeaders error: %v", err)
	}
	if headers == nil {
		t.Error("headers should not be nil")
	}
	if headers["x-goog-ext-525001261-jspb"] == "" {
		t.Error("model header should be set")
	}
	if headers["x-goog-ext-73010989-jspb"] != "[0]" {
		t.Error("x-goog-ext-73010989-jspb should be [0]")
	}
}

func TestBuildGeminiModelHeadersLoggedInNeon(t *testing.T) {
	// Test logged-in Neon model (ModelNumber=3, CapacityField=12)
	// Browser header uses FIXED indices (no offset):
	// [0]=1, [4]=null (model fingerprint only on model-switch aPya6c), [6]=locale, [8]=capabilities,
	// [15]=modeNumber (Neon=3), [16]=thinkingLevel, [17]=generationID, [18]=buildLabel,
	// [23]=timezone, [24]=featureFlags, [11]=capacity (CapacityField-1)
	// Auth capabilities: [4,33,22,5,6,8,16,19,20,38,41]
	// Auth feature flags: [1,null,null,null,1]
	// NO WAA token in -jspb and NO x-goog-ext-waa-token header
	model := geminiModel{
		ModelNumber:   3, // Neon mode number per otAQ7b field[17]
		Capacity:      2,
		CapacityField: 12,
		ModelID:       "e6fa609c3fa255c0",
		Language:      "en",
		BuildLabel:    "boq_gemini-web-uiserver_20261214.04_p0",
		Timezone:      "Europe/Istanbul",
	}
	headers, err := buildGeminiModelHeaders(model, "req-123", "gen-456", 0)
	if err != nil {
		t.Fatalf("buildGeminiModelHeaders error: %v", err)
	}
	if headers == nil {
		t.Fatal("headers should not be nil")
	}
	headerVal := headers["x-goog-ext-525001261-jspb"]
	if headerVal == "" {
		t.Fatal("model header should be set")
	}

	// Parse the header to verify indices
	var hdr []interface{}
	if err := json.Unmarshal([]byte(headerVal), &hdr); err != nil {
		t.Fatalf("failed to unmarshal header: %v", err)
	}

	// Verify key browser fields (FIXED indices, no offset)
	// Index 0 = version (1)
	if v, ok := hdr[0].(float64); !ok || int(v) != 1 {
		t.Errorf("hdr[0] = %v (type %T), want 1 (float64)", hdr[0], hdr[0])
	}
	// Index 4 = model fingerprint (null on regular requests, only set on model-switch aPya6c)
	if hdr[4] != nil {
		t.Errorf("hdr[4] = %v (type %T), want null (model fingerprint only on model-switch)", hdr[4], hdr[4])
	}
	// Index 6 = locale
	if hdr[6] != "en" {
		t.Errorf("hdr[6] = %v (type %T), want 'en'", hdr[6], hdr[6])
	}
	// Index 8 = capabilities array (auth path: [4,33,22,5,6,8,16,19,20,38,41])
	caps, ok := hdr[8].([]interface{})
	if !ok || len(caps) != 11 {
		t.Errorf("hdr[8] = %v (type %T), should be auth capabilities array of length 11", hdr[8], hdr[8])
	} else {
		expectedCaps := []int{4, 33, 22, 5, 6, 8, 16, 19, 20, 38, 41}
		for i, exp := range expectedCaps {
			if v, ok := caps[i].(float64); !ok || int(v) != exp {
				t.Errorf("hdr[8][%d] = %v, want %d", i, caps[i], exp)
			}
		}
	}
	// Index 11 = capacity (at CapacityField-1 = 11)
	if v, ok := hdr[11].(float64); !ok || int(v) != 2 {
		t.Errorf("hdr[11] = %v (type %T), want 2 (capacity)", hdr[11], hdr[11])
	}
	// Index 14 = mode number (Neon=3, FIXED index)
	if v, ok := hdr[14].(float64); !ok || int(v) != 3 {
		t.Errorf("hdr[14] = %v (type %T), want 3 (Neon mode number)", hdr[14], hdr[14])
	}
	// Index 15 = thinking level
	if v, ok := hdr[15].(float64); !ok || int(v) != 0 {
		t.Errorf("hdr[15] = %v (type %T), want 0 (thinking level)", hdr[15], hdr[15])
	}
	// Index 16 = generation ID
	if hdr[16] != "gen-456" {
		t.Errorf("hdr[16] = %v (type %T), want 'gen-456'", hdr[16], hdr[16])
	}
	// Index 17 = build label
	buildLabelArr, ok := hdr[17].([]interface{})
	if !ok || len(buildLabelArr) == 0 || buildLabelArr[0] != "boq_gemini-web-uiserver_20261214.04_p0" {
		t.Errorf("hdr[17] = %v (type %T), want build label", hdr[17], hdr[17])
	}
	// Index 27 = timezone
	if hdr[27] != "Europe/Istanbul" {
		t.Errorf("hdr[27] = %v (type %T), want 'Europe/Istanbul'", hdr[27], hdr[27])
	}
	// Index 28 = feature flags (auth: [1,null,null,null,1])
	flags, ok := hdr[28].([]interface{})
	if !ok || len(flags) != 5 {
		t.Errorf("hdr[28] = %v (type %T), want feature flags array of length 5", hdr[28], hdr[28])
	} else {
		v0, ok0 := flags[0].(float64)
		v4, ok4 := flags[4].(float64)
		if !ok0 || int(v0) != 1 || !ok4 || int(v4) != 1 {
			t.Errorf("hdr[28] = %v, want feature flags [1,null,null,null,1]", hdr[28])
		}
		// Verify middle elements are null
		for i := 1; i <= 3; i++ {
			if flags[i] != nil {
				t.Errorf("hdr[28][%d] = %v, want null", i, flags[i])
			}
		}
	}
	// NO WAA token at index 29 (browser puts WAA only in processSession -bin)
	if len(hdr) > 29 && hdr[29] != nil {
		t.Errorf("hdr[29] = %v, want null (no WAA token in -jspb)", hdr[29])
	}
	// NO x-goog-ext-waa-token header
	if _, ok := headers["x-goog-ext-waa-token"]; ok {
		t.Error("x-goog-ext-waa-token header should not be present (browser doesn't send it)")
	}
}

func TestBuildGeminiModelHeadersLoggedInCarbon(t *testing.T) {
	// Test logged-in Carbon model (ModelNumber=3, CapacityField=12)
	// Same fixed indices as Neon, with different ModelID and thinking level
	model := geminiModel{
		ModelNumber:   3, // Carbon mode number per otAQ7b field[17]
		Capacity:      3,
		CapacityField: 12,
		ModelID:       "fbb127bb056c9593",
		Language:      "en",
		BuildLabel:    "boq_gemini-web-uiserver_20261214.04_p0",
		Timezone:      "Europe/Istanbul",
	}
	headers, err := buildGeminiModelHeaders(model, "req-123", "gen-456", 4)
	if err != nil {
		t.Fatalf("buildGeminiModelHeaders error: %v", err)
	}
	if headers == nil {
		t.Fatal("headers should not be nil")
	}
	headerVal := headers["x-goog-ext-525001261-jspb"]
	if headerVal == "" {
		t.Fatal("model header should be set")
	}

	var hdr []interface{}
	if err := json.Unmarshal([]byte(headerVal), &hdr); err != nil {
		t.Fatalf("failed to unmarshal header: %v", err)
	}

	// Index 4 = model fingerprint (null on regular requests)
	if hdr[4] != nil {
		t.Errorf("hdr[4] = %v (type %T), want null (model fingerprint only on model-switch)", hdr[4], hdr[4])
	}
	// Index 14 = mode number (Carbon=3, FIXED index)
	if v, ok := hdr[14].(float64); !ok || int(v) != 3 {
		t.Errorf("hdr[14] = %v (type %T), want 3 (Carbon mode number)", hdr[14], hdr[14])
	}
	// Index 15 = thinking level (Carbon has thinking=4)
	if v, ok := hdr[15].(float64); !ok || int(v) != 4 {
		t.Errorf("hdr[15] = %v (type %T), want 4 (Carbon thinking level)", hdr[15], hdr[15])
	}
	// Auth capabilities and feature flags same as Neon
	caps, ok := hdr[8].([]interface{})
	if !ok || len(caps) != 11 {
		t.Errorf("hdr[8] should be auth capabilities array of length 11")
	}
	flags, ok := hdr[28].([]interface{})
	if !ok || len(flags) != 5 {
		t.Errorf("hdr[28] should be auth feature flags array of length 5")
	}
	// NO WAA token at index 29
	if len(hdr) > 29 && hdr[29] != nil {
		t.Errorf("hdr[29] = %v, want null (no WAA token in -jspb)", hdr[29])
	}
	// NO x-goog-ext-waa-token header
	if _, ok := headers["x-goog-ext-waa-token"]; ok {
		t.Error("x-goog-ext-waa-token header should not be present")
	}
}

func TestBuildGeminiModelHeadersAnonymous(t *testing.T) {
	// Test anonymous/reload model (CapacityField=0)
	// Browser anon header (from waa-reload-capture.json):
	// [1,null,null,null,null,null,"tr",null,[4,33,22,6,16,19,20,38,43],null,null,null,null,null,null,null,"genID",["buildLabel"],null,null,null,null,null,null,null,null,null,"Europe/Istanbul",[1]]
	// Indices: 0, 6, 8, 17, 18, 23, 24 (NO 4, 15, 16)
	// Anon capabilities: [4,33,22,6,16,19,20,38,43]
	// Anon feature flags: [1] (not [1,null,null,null,1])
	model := geminiModel{
		ModelNumber:   1,
		Capacity:      1,
		CapacityField: 0, // Anonymous marker
		Language:      "tr",
		BuildLabel:    "boq_gemini-web-uiserver_20261214.04_p0",
		Timezone:      "Europe/Istanbul",
	}
	headers, err := buildGeminiModelHeaders(model, "req-123", "gen-456", 4)
	if err != nil {
		t.Fatalf("buildGeminiModelHeaders error: %v", err)
	}
	if headers == nil {
		t.Fatal("headers should not be nil")
	}
	headerVal := headers["x-goog-ext-525001261-jspb"]
	if headerVal == "" {
		t.Fatal("model header should be set for anon too (browser sends it)")
	}

	var hdr []interface{}
	if err := json.Unmarshal([]byte(headerVal), &hdr); err != nil {
		t.Fatalf("failed to unmarshal header: %v", err)
	}

	// Index 0 = version (1)
	if v, ok := hdr[0].(float64); !ok || int(v) != 1 {
		t.Errorf("hdr[0] = %v, want 1", hdr[0])
	}
	// Index 4 = model fingerprint (null for anon)
	if hdr[4] != nil {
		t.Errorf("hdr[4] = %v, want null (anon has no model fingerprint)", hdr[4])
	}
	// Index 6 = locale
	if hdr[6] != "tr" {
		t.Errorf("hdr[6] = %v, want 'tr'", hdr[6])
	}
	// Index 8 = capabilities (anon: [4,33,22,6,16,19,20,38,43])
	caps, ok := hdr[8].([]interface{})
	if !ok || len(caps) != 9 {
		t.Errorf("hdr[8] = %v, want anon capabilities array of length 9", hdr[8])
	} else {
		expectedCaps := []int{4, 33, 22, 6, 16, 19, 20, 38, 43}
		for i, exp := range expectedCaps {
			if v, ok := caps[i].(float64); !ok || int(v) != exp {
				t.Errorf("hdr[8][%d] = %v, want %d", i, caps[i], exp)
			}
		}
	}
	// Index 15 = null (no mode number for anon)
	if hdr[14] != nil {
		t.Errorf("hdr[14] = %v, want null (anon has no mode number)", hdr[14])
	}
	// Index 16 = null (no thinking level for anon)
	if hdr[15] != nil {
		t.Errorf("hdr[15] = %v, want null (anon has no thinking level)", hdr[15])
	}
	// Index 17 = generation ID
	if hdr[16] != "gen-456" {
		t.Errorf("hdr[16] = %v, want 'gen-456'", hdr[16])
	}
	// Index 18 = build label
	if model.BuildLabel != "" {
		buildLabelArr, ok := hdr[17].([]interface{})
		if !ok || len(buildLabelArr) == 0 || buildLabelArr[0] != model.BuildLabel {
			t.Errorf("hdr[17] = %v, want build label", hdr[17])
		}
	}
	// Index 23 = timezone
	if hdr[27] != "Europe/Istanbul" {
		t.Errorf("hdr[27] = %v, want 'Europe/Istanbul'", hdr[27])
	}
	// Index 24 = feature flags (anon: [1])
	flags, ok := hdr[28].([]interface{})
	if !ok || len(flags) != 1 {
		t.Errorf("hdr[28] = %v, want anon feature flags [1] (length 1)", hdr[28])
	} else {
		if v, ok := flags[0].(float64); !ok || int(v) != 1 {
			t.Errorf("hdr[28][0] = %v, want 1", flags[0])
		}
	}
	// NO x-goog-ext-waa-token header
	if _, ok := headers["x-goog-ext-waa-token"]; ok {
		t.Error("x-goog-ext-waa-token header should not be present")
	}
}

func TestCleanResponseTextElicitations(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name: "complete ElicitationsGroup block",
			input: "Here is your answer.\n\n<ElicitationsGroup title=\"Next steps\">\n" +
				"  <Elicitation label=\"Option 1\" prompt=\"Do 1\"/>\n" +
				"  <Elicitation label=\"Option 2\">Do 2</Elicitation>\n" +
				"</ElicitationsGroup>\n\n",
			want: "Here is your answer.",
		},
		{
			name:  "standalone self-closing and paired Elicitation tags",
			input: "First line.\n<Elicitation label=\"Quick chip\"/>\nMiddle line.\n<Elicitation id=\"2\">Chip body</Elicitation>\nLast line.",
			want:  "First line.\n\nMiddle line.\n\nLast line.",
		},
		{
			name:  "partial unclosed trailing ElicitationsGroup during streaming",
			input: "Streaming answer so far.\n\n<ElicitationsGroup title=\"Suggestions\">\n  <Elicitation label=\"Par",
			want:  "Streaming answer so far.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := cleanResponseText(tt.input)
			if got != tt.want {
				t.Errorf("cleanResponseText() = %q, want %q", got, tt.want)
			}
		})
	}
}

type streamMockRoundTripper func(*http.Request) (*http.Response, error)

func (f streamMockRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestExecuteGeminiStreamSkipsCannedErrorBeforeReplacement(t *testing.T) {
	makeFrame := func(text string) string {
		payload := []interface{}{
			nil,
			[]interface{}{"c_1", "r_1"},
			nil,
			nil,
			[]interface{}{
				[]interface{}{"rc_1", []interface{}{text}},
			},
		}
		payloadBytes, _ := json.Marshal(payload)
		frame := []interface{}{
			[]interface{}{"wrb.fr", nil, string(payloadBytes)},
		}
		frameBytes, _ := json.Marshal(frame)
		return string(frameBytes) + "\n"
	}

	cannedErr := "I seem to be encountering an error. Can I try something else for you?"
	replacement := "Mevcut terminal çıktısına göre tüm servisler çalışıyor."
	mockBody := ")]}'\n" +
		makeFrame(cannedErr) +
		makeFrame(replacement) +
		"[[\"e\",4,null,null,123]]\n"

	client := &Client{
		at:           "test-at",
		buildLabel:   "test-bl",
		sessionID:    "test-sid",
		language:     "en",
		errorReplies: defaultErrorReplies,
		httpClient: &http.Client{
			Transport: streamMockRoundTripper(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(mockBody)),
					Header:     make(http.Header),
				}, nil
			}),
		},
	}

	var emitted strings.Builder
	model := geminiModel{ModelNumber: 2, Capacity: 1, CapacityField: 12}
	finalText, _, _, _, _, _, _, _, err := executeGeminiStream(
		context.Background(),
		client,
		"test prompt",
		model,
		0,
		nil,
		nil,
		false,
		nil,
		func(contentDelta, reasoningDelta string) {
			emitted.WriteString(contentDelta)
		},
	)
	if err != nil {
		t.Fatalf("executeGeminiStream unexpected error: %v", err)
	}
	if strings.Contains(emitted.String(), "encountering an error") {
		t.Errorf("onDelta should never receive canned error reply, got: %q", emitted.String())
	}
	if emitted.String() != replacement {
		t.Errorf("emitted = %q, want %q", emitted.String(), replacement)
	}
	if finalText != replacement {
		t.Errorf("finalText = %q, want %q", finalText, replacement)
	}

	// Stream containing ONLY the canned error reply should return errGeminiErrorReply
	errorOnlyBody := ")]}'\n" + makeFrame(cannedErr) + "[[\"e\",4,null,null,123]]\n"
	client.httpClient.Transport = streamMockRoundTripper(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(errorOnlyBody)),
			Header:     make(http.Header),
		}, nil
	})
	emitted.Reset()
	_, _, _, _, _, _, _, _, errOnly := executeGeminiStream(
		context.Background(),
		client,
		"test prompt",
		model,
		0,
		nil,
		nil,
		false,
		nil,
		func(contentDelta, reasoningDelta string) {
			emitted.WriteString(contentDelta)
		},
	)
	if !errors.Is(errOnly, errGeminiErrorReply) {
		t.Errorf("expected errGeminiErrorReply for error-only stream, got: %v", errOnly)
	}
	if emitted.Len() != 0 {
		t.Errorf("expected no deltas emitted for error-only stream, got: %q", emitted.String())
	}
}

func TestExecuteGeminiStreamFailureReplyFlag(t *testing.T) {
	makeFlaggedFrame := func(text string, flag any) string {
		payload := make([]interface{}, 32)
		payload[1] = []interface{}{"c_1", "r_1"}
		payload[4] = []interface{}{
			[]interface{}{"rc_1", []interface{}{text}},
		}
		payload[31] = flag
		payloadBytes, _ := json.Marshal(payload)
		frame := []interface{}{
			[]interface{}{"wrb.fr", nil, string(payloadBytes)},
		}
		frameBytes, _ := json.Marshal(frame)
		return string(frameBytes) + "\n"
	}

	truncatedErr := "I encountered an error doing what you asked. Could"
	model := geminiModel{ModelNumber: 2, Capacity: 1, CapacityField: 12}

	for _, tc := range []struct {
		name string
		flag any
	}{
		{"bool true", true},
		{"numeric 1", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mockBody := ")]}'\n" + makeFlaggedFrame(truncatedErr, tc.flag) + "[[\"e\",4,null,null,123]]\n"
			client := &Client{
				at:           "test-at",
				buildLabel:   "test-bl",
				sessionID:    "test-sid",
				language:     "en",
				errorReplies: defaultErrorReplies,
				httpClient: &http.Client{
					Transport: streamMockRoundTripper(func(r *http.Request) (*http.Response, error) {
						return &http.Response{
							StatusCode: http.StatusOK,
							Body:       io.NopCloser(strings.NewReader(mockBody)),
							Header:     make(http.Header),
						}, nil
					}),
				},
			}
			var emitted strings.Builder
			_, _, _, _, _, _, _, _, err := executeGeminiStream(
				context.Background(),
				client,
				"test prompt",
				model,
				0,
				nil,
				nil,
				false,
				nil,
				func(contentDelta, reasoningDelta string) {
					emitted.WriteString(contentDelta)
				},
			)
			if !errors.Is(err, errGeminiErrorReply) {
				t.Errorf("expected errGeminiErrorReply when payload[31]=%v, got: %v", tc.flag, err)
			}
			if emitted.Len() != 0 {
				t.Errorf("expected zero deltas emitted when payload[31]=%v, got: %q", tc.flag, emitted.String())
			}
		})
	}

	// Normal prose (even starting with "I encountered...") when payload[31] is false/nil succeeds normally
	normalText := "I encountered an interesting edge case while analyzing your logs."
	normalBody := ")]}'\n" + makeFlaggedFrame(normalText, false) + "[[\"e\",4,null,null,123]]\n"
	client := &Client{
		at:           "test-at",
		buildLabel:   "test-bl",
		sessionID:    "test-sid",
		language:     "en",
		errorReplies: defaultErrorReplies,
		httpClient: &http.Client{
			Transport: streamMockRoundTripper(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(normalBody)),
					Header:     make(http.Header),
				}, nil
			}),
		},
	}
	var emitted strings.Builder
	finalText, _, _, _, _, _, _, _, err := executeGeminiStream(
		context.Background(),
		client,
		"test prompt",
		model,
		0,
		nil,
		nil,
		false,
		nil,
		func(contentDelta, reasoningDelta string) {
			emitted.WriteString(contentDelta)
		},
	)
	if err != nil {
		t.Fatalf("unexpected error for normal prose with payload[31]=false: %v", err)
	}
	if finalText != normalText || emitted.String() != normalText {
		t.Errorf("got finalText=%q emitted=%q, want %q", finalText, emitted.String(), normalText)
	}
}

func TestBuildGeminiModelHeadersCapacityFieldAbove29(t *testing.T) {
	model := geminiModel{
		ModelNumber:   3,
		Capacity:      7,
		CapacityField: 35,
		Language:      "tr",
		BuildLabel:    "boq_gemini-web-uiserver_20261214.04_p0",
		Timezone:      "Europe/Istanbul",
	}
	headers, err := buildGeminiModelHeaders(model, "req-cap", "gen-cap", 2)
	if err != nil {
		t.Fatalf("buildGeminiModelHeaders error: %v", err)
	}

	var hdr []interface{}
	if err := json.Unmarshal([]byte(headers["x-goog-ext-525001261-jspb"]), &hdr); err != nil {
		t.Fatalf("unmarshal header error: %v", err)
	}
	if len(hdr) != 35 {
		t.Fatalf("len(hdr) = %d, want 35", len(hdr))
	}
	if v, ok := hdr[34].(float64); !ok || int(v) != 7 {
		t.Errorf("hdr[34] = %v, want 7 (Capacity at CapacityField-1)", hdr[34])
	}
	if hdr[6] != "tr" {
		t.Errorf("hdr[6] = %v, want 'tr'", hdr[6])
	}
	if v, ok := hdr[14].(float64); !ok || int(v) != 3 {
		t.Errorf("hdr[14] = %v, want 3", hdr[14])
	}
	if v, ok := hdr[15].(float64); !ok || int(v) != 2 {
		t.Errorf("hdr[15] = %v, want 2", hdr[15])
	}
	if flags, ok := hdr[28].([]interface{}); !ok || len(flags) != 5 {
		t.Errorf("hdr[28] = %v, want 5-element feature flags", hdr[28])
	}
}
