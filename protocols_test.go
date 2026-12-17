package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDecodeAndBuildAnthropic(t *testing.T) {
	raw := []byte(`{
		"model": "gemini-4-neon",
		"system": [{"type": "text", "text": "Be concise."}],
		"messages": [
			{
				"role": "user",
				"content": [
					{"type": "text", "text": "Inspect this image"},
					{"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": "iVBORw0KGgo="}}
				]
			},
			{
				"role": "assistant",
				"content": [
					{"type": "tool_use", "id": "toolu_1", "name": "describe", "input": {"detail": "high"}}
				]
			},
			{
				"role": "user",
				"content": [
					{"type": "tool_result", "tool_use_id": "toolu_1", "content": "blue square"}
				]
			}
		],
		"tools": [
			{"name": "describe", "description": "Describe image", "input_schema": {"type": "object", "properties": {"detail": {"type": "string"}}}}
		],
		"tool_choice": {"type": "any"},
		"stop_sequences": ["DONE"],
		"thinking": {"type": "enabled", "budget_tokens": 16000}
	}`)

	req, err := decodeAnthropicRequest(raw, "gemini-auto")
	if err != nil {
		t.Fatalf("decodeAnthropicRequest error: %v", err)
	}
	if req.Model != "gemini-4-neon" {
		t.Errorf("model = %q, want gemini-4-neon", req.Model)
	}
	if req.ReasoningEffort != "high" {
		t.Errorf("ReasoningEffort = %q, want high", req.ReasoningEffort)
	}
	if req.ToolChoice != "required" {
		t.Errorf("ToolChoice = %#v, want required", req.ToolChoice)
	}
	if len(req.Tools) != 1 {
		t.Fatalf("len(Tools) = %d, want 1", len(req.Tools))
	}
	if len(req.Messages) != 4 {
		t.Fatalf("len(Messages) = %d, want 4 (system, user, assistant tool_use, tool_result)", len(req.Messages))
	}
	if req.Messages[3].Role != "tool" || req.Messages[3].ToolCallID != "toolu_1" {
		t.Errorf("unexpected tool_result message: %+v", req.Messages[3])
	}

	respBytes, err := buildAnthropicResponse("gemini-4-neon", "Done", "Thinking...", []openAIToolCall{
		{ID: "call_1", Type: "function", Function: openAIFunctionCallDesc{Name: "describe", Arguments: `{"detail":"high"}`}},
	}, map[string]int{"prompt_tokens": 10, "completion_tokens": 20})
	if err != nil {
		t.Fatalf("buildAnthropicResponse error: %v", err)
	}
	var resp map[string]any
	if err := json.Unmarshal(respBytes, &resp); err != nil {
		t.Fatalf("unmarshal anthropic response: %v", err)
	}
	if resp["type"] != "message" || resp["stop_reason"] != "tool_use" {
		t.Errorf("unexpected anthropic response: %+v", resp)
	}
}

func TestDecodeAndBuildResponses(t *testing.T) {
	raw := []byte(`{
		"model": "gemini-4-hydrogen",
		"instructions": "You are a helpful assistant.",
		"input": [
			{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "Run check"}]},
			{"type": "function_call", "call_id": "fc_1", "name": "check", "arguments": "{\"path\":\".\"}"},
			{"type": "function_call_output", "call_id": "fc_1", "output": "ok"}
		],
		"tools": [
			{"type": "function", "name": "check", "description": "Check repo", "parameters": {"type": "object"}}
		],
		"reasoning": {"effort": "medium"}
	}`)

	req, err := decodeResponsesRequest(raw, "gemini-auto")
	if err != nil {
		t.Fatalf("decodeResponsesRequest error: %v", err)
	}
	if req.Model != "gemini-4-hydrogen" || req.ReasoningEffort != "medium" {
		t.Errorf("unexpected model/effort: %q / %q", req.Model, req.ReasoningEffort)
	}
	if len(req.Messages) != 4 {
		t.Fatalf("len(Messages) = %d, want 4", len(req.Messages))
	}
	if req.Messages[3].Role != "tool" || req.Messages[3].ToolCallID != "fc_1" {
		t.Errorf("unexpected function_call_output: %+v", req.Messages[3])
	}

	respBytes, err := buildResponsesResponse("gemini-4-hydrogen", "All green", "Checked files", nil, map[string]int{"prompt_tokens": 5, "completion_tokens": 7, "total_tokens": 12})
	if err != nil {
		t.Fatalf("buildResponsesResponse error: %v", err)
	}
	var resp map[string]any
	if err := json.Unmarshal(respBytes, &resp); err != nil {
		t.Fatalf("unmarshal responses: %v", err)
	}
	if resp["object"] != "response" || resp["status"] != "completed" {
		t.Errorf("unexpected responses payload: %+v", resp)
	}
}

func TestDecodeAndBuildGeminiNative(t *testing.T) {
	raw := []byte(`{
		"systemInstruction": {"parts": [{"text": "Answer in JSON."}]},
		"contents": [
			{"role": "user", "parts": [{"text": "Lookup Tokyo"}]},
			{"role": "model", "parts": [{"functionCall": {"name": "weather", "args": {"city": "Tokyo"}}}]},
			{"role": "user", "parts": [{"functionResponse": {"name": "weather", "response": {"temp": 20}}}]}
		],
		"tools": [
			{"functionDeclarations": [{"name": "weather", "description": "Get weather", "parameters": {"type": "object"}}]}
		],
		"generationConfig": {"responseMimeType": "application/json", "stopSequences": ["END"]}
	}`)

	req, err := decodeGeminiNativeRequest(raw, "gemini-4-neon")
	if err != nil {
		t.Fatalf("decodeGeminiNativeRequest error: %v", err)
	}
	if len(req.Messages) != 4 || len(req.Tools) != 1 {
		t.Fatalf("unexpected decoded messages=%d tools=%d", len(req.Messages), len(req.Tools))
	}
	if !hasJSONResponseFormat(req.ResponseFormat) {
		t.Error("expected responseMimeType=application/json to enable JSON response_format")
	}

	respBytes, err := buildGeminiNativeResponse(`{"temp":20}`, "", nil, map[string]int{"prompt_tokens": 8, "completion_tokens": 4, "total_tokens": 12})
	if err != nil {
		t.Fatalf("buildGeminiNativeResponse error: %v", err)
	}
	var resp map[string]any
	if err := json.Unmarshal(respBytes, &resp); err != nil {
		t.Fatalf("unmarshal gemini native response: %v", err)
	}
	cands, _ := resp["candidates"].([]any)
	if len(cands) != 1 {
		t.Fatalf("expected 1 candidate, got %d", len(cands))
	}
}

func TestHandleMethodModelRoute(t *testing.T) {
	cases := []struct {
		model       string
		wantHandled bool
		wantModel   string
	}{
		{"gemini-web/gemini-4-hydrogen", true, "gemini-4-hydrogen"},
		{"google/gemini-4-neon", true, "gemini-4-neon"},
		{"models/gemini-auto", true, "gemini-auto"},
		{"gpt-4o", false, ""},
	}
	for _, tc := range cases {
		reqBytes, _ := json.Marshal(modelRouteRequest{RequestedModel: tc.model})
		raw, err := handleMethod(methodModelRoute, reqBytes)
		if err != nil {
			t.Fatalf("model.route(%q) error: %v", tc.model, err)
		}
		var env envelope
		if err := json.Unmarshal(raw, &env); err != nil || !env.OK {
			t.Fatalf("envelope error: %v", err)
		}
		var resp modelRouteResponse
		if err := json.Unmarshal(env.Result, &resp); err != nil {
			t.Fatalf("unmarshal route response: %v", err)
		}
		if resp.Handled != tc.wantHandled {
			t.Errorf("model.route(%q).Handled = %v, want %v", tc.model, resp.Handled, tc.wantHandled)
		}
		if tc.wantHandled && (resp.TargetKind != "self" || resp.Target != pluginID || resp.TargetModel != tc.wantModel) {
			t.Errorf("model.route(%q) = %+v, want target_kind=self target=%s model=%s", tc.model, resp, pluginID, tc.wantModel)
		}
	}
}

func TestExtractGeneratedImageURLs(t *testing.T) {
	payload := []any{
		nil, nil, nil, nil,
		[]any{
			[]any{
				"rc_1",
				[]any{"Here is your image."},
				nil, nil,
				[]any{"https://lh3.googleusercontent.com/gg/image_from_c4"},
				nil, nil, nil, nil, nil, nil, nil,
				[]any{
					[]any{
						nil, nil, nil, nil, nil, nil, nil,
						[]any{nil, nil, nil, "https://lh3.googleusercontent.com/rd-gg/image_from_c12"},
					},
				},
			},
		},
	}
	urls := extractGeneratedImageURLs(payload)
	if len(urls) != 2 {
		t.Fatalf("expected 2 unique generated image URLs, got %d: %v", len(urls), urls)
	}
	appended := appendGeneratedImagesMarkdown("Here is your image.", urls)
	if !strings.Contains(appended, "![Generated Image](https://lh3.googleusercontent.com/gg/image_from_c4)") ||
		!strings.Contains(appended, "![Generated Image](https://lh3.googleusercontent.com/rd-gg/image_from_c12)") {
		t.Errorf("unexpected appended markdown: %q", appended)
	}
}

func TestNormalizeProtocol(t *testing.T) {
	tests := []struct {
		format       string
		sourceFormat string
		expected     string
	}{
		{"chat-completions", "", protocolChatCompletions},
		{"openai", "", protocolChatCompletions},
		{"responses", "", protocolResponses},
		{"openai-responses", "", protocolResponses},
		{"openai-response", "", protocolResponses},
		{"response", "", protocolResponses},
		{"codex", "", protocolResponses},
		{"anthropic", "", protocolAnthropic},
		{"claude", "", protocolAnthropic},
		{"gemini", "", protocolGemini},
		{"google", "", protocolGemini},
		{"gemini-native", "", protocolGemini},
		{"", "responses", protocolResponses},
		{"", "openai-response", protocolResponses},
		{"unknown", "", protocolChatCompletions}, // default
	}

	for _, tt := range tests {
		result := normalizeProtocol(tt.format, tt.sourceFormat)
		if result != tt.expected {
			t.Errorf("normalizeProtocol(%q, %q) = %q, want %q", tt.format, tt.sourceFormat, result, tt.expected)
		}
	}
}

func TestDetectProtocol(t *testing.T) {
	// Responses API payload (has "input", no "messages")
	responsesPayload := []byte(`{"model": "gpt-4", "input": [{"type": "message", "role": "user", "content": "Hello"}]}`)

	// Chat Completions payload (has "messages")
	chatPayload := []byte(`{"model": "gpt-4", "messages": [{"role": "user", "content": "Hello"}]}`)

	// Both input and messages - should prefer chat-completions
	bothPayload := []byte(`{"model": "gpt-4", "input": "test", "messages": [{"role": "user", "content": "Hello"}]}`)

	tests := []struct {
		name         string
		format       string
		sourceFormat string
		payload      []byte
		expected     string
	}{
		// Explicit format should be respected
		{"explicit chat-completions", "chat-completions", "", responsesPayload, protocolChatCompletions},
		{"explicit openai", "openai", "", responsesPayload, protocolChatCompletions},
		{"explicit responses", "responses", "", chatPayload, protocolResponses},
		{"explicit openai-responses", "openai-responses", "", chatPayload, protocolResponses},
		{"explicit openai-response", "openai-response", "", chatPayload, protocolResponses},
		{"explicit response", "response", "", chatPayload, protocolResponses},
		{"explicit codex", "codex", "", chatPayload, protocolResponses},

		// Auto-detection from payload when format is ambiguous
		{"auto-detect responses from input", "", "", responsesPayload, protocolResponses},
		{"auto-detect chat from messages", "", "", chatPayload, protocolChatCompletions},
		{"auto-detect prefers chat when both present", "", "", bothPayload, protocolChatCompletions},

		// Source format
		{"source format responses", "", "responses", chatPayload, protocolResponses},
		{"source format openai-response", "", "openai-response", chatPayload, protocolResponses},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := detectProtocol(tt.format, tt.sourceFormat, tt.payload)
			if result != tt.expected {
				t.Errorf("detectProtocol(%q, %q, payload) = %q, want %q", tt.format, tt.sourceFormat, result, tt.expected)
			}
		})
	}
}
