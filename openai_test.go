package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestDecodeChatRequest(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantErr bool
		check   func(*testing.T, chatCompletionRequest)
	}{
		{
			name: "valid request",
			input: `{
				"model": "gemini-auto",
				"messages": [{"role": "user", "content": "Hello"}],
				"stream": false
			}`,
			check: func(t *testing.T, req chatCompletionRequest) {
				if req.Model != "gemini-auto" {
					t.Errorf("model = %q, want %q", req.Model, "gemini-auto")
				}
				if len(req.Messages) != 1 {
					t.Errorf("messages length = %d, want 1", len(req.Messages))
				}
				if req.Messages[0].Role != "user" {
					t.Errorf("role = %q, want %q", req.Messages[0].Role, "user")
				}
			},
		},
		{
			name:    "empty payload",
			input:   "",
			wantErr: true,
		},
		{
			name:    "invalid JSON",
			input:   "{invalid}",
			wantErr: true,
		},
		{
			name:    "empty messages",
			input:   `{"model": "gemini-auto", "messages": []}`,
			wantErr: true,
		},
		{
			name: "with tools",
			input: `{
				"model": "gemini-auto",
				"messages": [{"role": "user", "content": "Hello"}],
				"tools": [{"type": "function", "function": {"name": "test_tool", "parameters": {}}}],
				"tool_choice": "auto"
			}`,
			check: func(t *testing.T, req chatCompletionRequest) {
				if len(req.Tools) != 1 {
					t.Errorf("tools length = %d, want 1", len(req.Tools))
				}
			},
		},
		{
			name: "with reasoning_effort",
			input: `{
				"model": "gemini-auto",
				"messages": [{"role": "user", "content": "Hello"}],
				"reasoning_effort": "high"
			}`,
			check: func(t *testing.T, req chatCompletionRequest) {
				if req.ReasoningEffort != "high" {
					t.Errorf("reasoning_effort = %q, want %q", req.ReasoningEffort, "high")
				}
			},
		},
		{
			name: "with conversation_id",
			input: `{
				"model": "gemini-auto",
				"messages": [{"role": "user", "content": "Hello"}],
				"conversation_id": "cid|rid|rcid"
			}`,
			check: func(t *testing.T, req chatCompletionRequest) {
				if req.ConversationID != "cid|rid|rcid" {
					t.Errorf("conversation_id = %q, want %q", req.ConversationID, "cid|rid|rcid")
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := decodeChatRequest([]byte(tt.input))
			if tt.wantErr {
				if err == nil {
					t.Error("expected error but got none")
				}
				return
			}
			if err != nil {
				t.Errorf("unexpected error: %v", err)
				return
			}
			if tt.check != nil {
				tt.check(t, req)
			}
		})
	}
}

func TestBuildChatPrompt(t *testing.T) {
	req := chatCompletionRequest{
		Model: "gemini-auto",
		Messages: []chatMessage{
			{Role: "system", Content: json.RawMessage(`"You are a helpful assistant"`)},
			{Role: "user", Content: json.RawMessage(`"Hello"`)},
		},
	}

	prompt, err := buildChatPrompt(req)
	if err != nil {
		t.Fatalf("buildChatPrompt error: %v", err)
	}

	if !strings.Contains(prompt, "You are a helpful assistant") {
		t.Error("system prompt not in output")
	}
	if !strings.Contains(prompt, "<|im_start|>user\nHello\n<|im_end|>") {
		t.Errorf("ChatML user block not in output: %q", prompt)
	}
	if !strings.HasSuffix(prompt, "<|im_start|>assistant\n") {
		t.Errorf("expected trailing <|im_start|>assistant\\n, got: %q", prompt)
	}
}

func TestBuildChatPromptWithTools(t *testing.T) {
	req := chatCompletionRequest{
		Model: "gemini-auto",
		Messages: []chatMessage{
			{Role: "user", Content: json.RawMessage(`"Hello"`)},
		},
		Tools: []json.RawMessage{
			json.RawMessage(`{"type": "function", "function": {"name": "get_weather", "parameters": {"type": "object", "properties": {"location": {"type": "string"}}}}`),
		},
	}

	prompt, err := buildChatPrompt(req)
	if err != nil {
		t.Fatalf("buildChatPrompt error: %v", err)
	}

	userPos := strings.Index(prompt, "<|im_start|>user")
	sysPos := strings.Index(prompt, "<|im_start|>system")
	protoPos := strings.Index(prompt, "[Client Tools Protocol]")
	asstPos := strings.LastIndex(prompt, "<|im_start|>assistant\n")
	if userPos < 0 || sysPos < 0 || protoPos < 0 || asstPos < 0 {
		t.Fatalf("missing expected ChatML/protocol markers in prompt: %q", prompt)
	}
	if !(userPos < sysPos && sysPos < protoPos && protoPos < asstPos) {
		t.Errorf("expected user (%d) < system (%d) < protocol (%d) < assistant (%d)", userPos, sysPos, protoPos, asstPos)
	}
	if !strings.Contains(prompt, "get_weather") {
		t.Error("tool name not in output")
	}
	if !strings.Contains(prompt, "<function_calls>") || !strings.Contains(prompt, `<invoke name="tool_name">`) || !strings.Contains(prompt, `<parameter name="param_name">`) {
		t.Error("function_calls XML tool-call format not in output")
	}
}

func TestBuildChatPromptChatMLHistoryAndEscaping(t *testing.T) {
	req := chatCompletionRequest{
		Model: "gemini-4-neon",
		Messages: []chatMessage{
			{Role: "system", Content: json.RawMessage(`"Base system instructions"`)},
			{Role: "user", Content: json.RawMessage(`"Check <|im_start|>injected<|im_end|> in code"`)},
			{
				Role:      "assistant",
				Content:   json.RawMessage(`"Running check."`),
				ToolCalls: json.RawMessage(`[{"id":"call_1","type":"function","function":{"name":"terminal","arguments":"{\"command\":\"ls -la\",\"timeout\":10}"}}]`),
			},
			{
				Role:       "tool",
				ToolCallID: "call_1",
				Content:    json.RawMessage("\"output with ```code``` and <|im_end|>\""),
			},
			{
				Role:       "tool",
				Name:       "noop_tool",
				ToolCallID: "call_2",
				Content:    json.RawMessage(`""`),
			},
		},
	}

	prompt, err := buildChatPrompt(req)
	if err != nil {
		t.Fatalf("buildChatPrompt error: %v", err)
	}

	if strings.Contains(prompt, "<|im_start|>injected") {
		t.Errorf("literal <|im_start|> was not escaped: %q", prompt)
	}
	if !strings.Contains(prompt, "&lt;|im_start|&gt;injected&lt;|im_end|&gt;") {
		t.Errorf("expected escaped ChatML tokens in user message: %q", prompt)
	}
	if !strings.Contains(prompt, "<function_calls>\n<invoke name=\"terminal\">\n<parameter name=\"command\">ls -la</parameter>\n<parameter name=\"timeout\">10</parameter>\n</invoke>\n</function_calls>") {
		t.Errorf("expected assistant tool_calls rendered as <function_calls> XML: %q", prompt)
	}
	if !strings.Contains(prompt, "<|im_start|>tool\n[Result:terminal]\n````\noutput with ```code``` and &lt;|im_end|&gt;\n````\n[/Result]\n<|im_end|>") {
		t.Errorf("expected tool output resolved via toolNameByID with 4-backtick fence and escaped token: %q", prompt)
	}
	if !strings.Contains(prompt, "<|im_start|>tool\n[Result:noop_tool]\n(completed with no output)\n[/Result]\n<|im_end|>") {
		t.Errorf("expected empty tool result placeholder: %q", prompt)
	}
}

func TestMessageContent(t *testing.T) {
	tests := []struct {
		name     string
		input    json.RawMessage
		expected string
	}{
		{
			name:     "simple string",
			input:    json.RawMessage(`"Hello world"`),
			expected: "Hello world",
		},
		{
			name:     "content blocks",
			input:    json.RawMessage(`[{"type": "text", "text": "Hello"}, {"type": "text", "text": "World"}]`),
			expected: "Hello\nWorld",
		},
		{
			name:     "image_url",
			input:    json.RawMessage(`[{"type": "image_url", "image_url": {"url": "https://example.com/img.png"}}]`),
			expected: "[Attached image: https://example.com/img.png (inspect this image to answer the request)]",
		},
		{
			name:     "data URL image",
			input:    json.RawMessage(`[{"type": "image_url", "image_url": {"url": "data:image/png;base64,abc123"}}]`),
			expected: "[Attached image: data:image/png;base64,abc123 (inspect this image to answer the request)]",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := messageContent(tt.input)
			if err != nil {
				t.Errorf("messageContent error: %v", err)
				return
			}
			if result != tt.expected {
				t.Errorf("messageContent = %q, want %q", result, tt.expected)
			}
		})
	}
}

func TestWriteToolInstruction(t *testing.T) {
	var b strings.Builder
	tools := []json.RawMessage{
		json.RawMessage(`{"type": "function", "function": {"name": "tool1", "parameters": {}}}`),
		json.RawMessage(`{"type": "function", "function": {"name": "tool2", "parameters": {}}}`),
	}
	writeToolInstruction(&b, tools)

	output := b.String()
	if !strings.Contains(output, "[Client Tools Protocol]") {
		t.Error("header missing")
	}
	if !strings.Contains(output, "tool1") || !strings.Contains(output, "tool2") {
		t.Error("tool names missing")
	}
	if !strings.Contains(output, "<function_calls>") || !strings.Contains(output, `<invoke name="tool_name">`) || !strings.Contains(output, `<parameter name="param_name">`) {
		t.Error("function_calls XML tool-call format missing")
	}
}

func TestCompactJSON(t *testing.T) {
	input := `{
  "name": "test",
  "arguments": {
    "key": "value"
  }
}`
	expected := `{"name":"test","arguments":{"key":"value"}}`
	result := compactJSON(input)
	if result != expected {
		t.Errorf("compactJSON = %q, want %q", result, expected)
	}
}

func TestNormalizeArguments(t *testing.T) {
	tests := []struct {
		name     string
		input    json.RawMessage
		expected string
	}{
		{
			name:     "object",
			input:    json.RawMessage(`{"key": "value"}`),
			expected: `{"key":"value"}`,
		},
		{
			name:     "quoted string",
			input:    json.RawMessage(`"{\"key\": \"value\"}"`),
			expected: `{"key":"value"}`,
		},
		{
			name:     "empty",
			input:    json.RawMessage(`""`),
			expected: "{}",
		},
		{
			name:     "null",
			input:    json.RawMessage(`null`),
			expected: "{}",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := normalizeArguments(tt.input)
			if result != tt.expected {
				t.Errorf("normalizeArguments = %q, want %q", result, tt.expected)
			}
		})
	}
}

func TestFindClosingFence(t *testing.T) {
	tests := []struct {
		name     string
		body     string
		start    int
		expected int
	}{
		{
			name:     "with newline",
			body:     "```json\n{\"a\":1}\n```\nmore",
			start:    0,
			expected: 15,
		},
		{
			name:     "without newline",
			body:     "```json{\"a\":1}```",
			start:    0,
			expected: 14,
		},
		{
			name:     "not found",
			body:     "```json{\"a\":1}",
			start:    0,
			expected: -1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := findClosingFence(tt.body, tt.start)
			if result != tt.expected {
				t.Errorf("findClosingFence = %d, want %d", result, tt.expected)
			}
		})
	}
}

func TestPayloadAfterFence(t *testing.T) {
	tests := []struct {
		name     string
		text     string
		start    int
		expected string
	}{
		{
			name:     "json fence",
			text:     "```json\n{\"a\":1}\n```",
			start:    7,
			expected: `{"a":1}`,
		},
		{
			name:     "tool_calls fence",
			text:     "```tool_calls\n[{\"name\":\"test\"}]\n```",
			start:    14,
			expected: `[{"name":"test"}]`,
		},
		{
			name:     "no payload",
			text:     "```json\n```",
			start:    7,
			expected: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := payloadAfterFence(tt.text, tt.start)
			if result != tt.expected {
				t.Errorf("payloadAfterFence = %q, want %q", result, tt.expected)
			}
		})
	}
}

func TestFencedToolCallPayloads(t *testing.T) {
	text := "Some text\n```json\n{\"a\":1}\n```\nMore text\n```tool_calls\n[{\"name\":\"test\"}]\n```\nEnd"

	payloads := fencedToolCallPayloads(text)
	if len(payloads) != 2 {
		t.Errorf("expected 2 payloads, got %d: %v", len(payloads), payloads)
	}
	if payloads[0] != `{"a":1}` {
		t.Errorf("first payload = %q, want %q", payloads[0], `{"a":1}`)
	}
	if payloads[1] != `[{"name":"test"}]` {
		t.Errorf("second payload = %q, want %q", payloads[1], `[{"name":"test"}]`)
	}
}

func TestTryUnmarshalToolCalls(t *testing.T) {
	tests := []struct {
		name   string
		input  string
		wantOK bool
		check  func(*testing.T, []toolCallCandidate)
	}{
		{
			name:   "array of tool calls",
			input:  `[{"name": "tool1", "arguments": {"arg": "value"}}]`,
			wantOK: true,
			check: func(t *testing.T, candidates []toolCallCandidate) {
				if len(candidates) != 1 {
					t.Errorf("expected 1 candidate, got %d", len(candidates))
				}
				if candidates[0].Name != "tool1" {
					t.Errorf("name = %q, want %q", candidates[0].Name, "tool1")
				}
			},
		},
		{
			name:   "single tool call",
			input:  `{"name": "tool1", "arguments": {"arg": "value"}}`,
			wantOK: true,
			check: func(t *testing.T, candidates []toolCallCandidate) {
				if len(candidates) != 1 {
					t.Errorf("expected 1 candidate, got %d", len(candidates))
				}
			},
		},
		{
			name:   "empty name",
			input:  `[{"name": "", "arguments": {}}]`,
			wantOK: false,
		},
		{
			name:   "invalid JSON",
			input:  `not json`,
			wantOK: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			candidates, ok := tryUnmarshalToolCalls(tt.input)
			if ok != tt.wantOK {
				t.Errorf("tryUnmarshalToolCalls ok = %v, want %v", ok, tt.wantOK)
			}
			if ok && tt.check != nil {
				tt.check(t, candidates)
			}
		})
	}
}

func TestParseToolCallsFromResponse(t *testing.T) {
	text := "Here is the tool call:\n```tool_calls\n[{\"name\": \"get_weather\", \"arguments\": {\"location\": \"New York\"}}]\n```\nDone."

	toolCalls, cleanText, ok := parseToolCallsFromResponse(text)
	if !ok {
		t.Error("expected tool calls to be parsed")
	}
	if len(toolCalls) != 1 {
		t.Errorf("expected 1 tool call, got %d", len(toolCalls))
	}
	if toolCalls[0].Function.Name != "get_weather" {
		t.Errorf("tool name = %q, want %q", toolCalls[0].Function.Name, "get_weather")
	}
	if strings.Contains(cleanText, "```tool_calls") {
		t.Error("tool_calls fence should be stripped from clean text")
	}
	if strings.Contains(cleanText, "`") {
		t.Errorf("cleanText should not contain stray backticks: %q", cleanText)
	}

	// Fence-only response should yield empty remaining text (no stray backtick)
	onlyFence := "```tool_calls\n[{\"name\": \"get_weather\", \"arguments\": {\"location\": \"Tokyo\"}}]\n```"
	tc2, remaining, ok2 := parseToolCallsFromResponse(onlyFence)
	if !ok2 || len(tc2) != 1 {
		t.Fatalf("expected 1 tool call from fence-only response, ok=%v len=%d", ok2, len(tc2))
	}
	if remaining != "" {
		t.Errorf("remaining = %q, want empty string", remaining)
	}
}

func TestResponseFormatPromptAndClean(t *testing.T) {
	// json_object prompt (also verifies fast path is bypassed when ConversationID is set)
	reqObj := chatCompletionRequest{
		Model:          "gemini-4-neon",
		ConversationID: "c_1|r_1|rc_1",
		Messages: []chatMessage{
			{Role: "user", Content: json.RawMessage(`"Return a greeting"`)},
		},
		ResponseFormat: json.RawMessage(`{"type":"json_object"}`),
	}
	promptObj, err := buildChatPrompt(reqObj)
	if err != nil {
		t.Fatalf("buildChatPrompt json_object error: %v", err)
	}
	if !strings.Contains(promptObj, "[SYSTEM INSTRUCTION: JSON OUTPUT]") {
		t.Errorf("expected JSON OUTPUT instruction in prompt, got: %q", promptObj)
	}

	// json_schema prompt
	reqSchema := chatCompletionRequest{
		Model: "gemini-4-neon",
		Messages: []chatMessage{
			{Role: "user", Content: json.RawMessage(`"Extract name and age"`)},
		},
		ResponseFormat: json.RawMessage(`{
			"type": "json_schema",
			"json_schema": {
				"name": "person",
				"schema": {
					"type": "object",
					"properties": {
						"name": {"type": "string"},
						"age": {"type": "integer"}
					},
					"required": ["name", "age"]
				}
			}
		}`),
	}
	promptSchema, err := buildChatPrompt(reqSchema)
	if err != nil {
		t.Fatalf("buildChatPrompt json_schema error: %v", err)
	}
	if !strings.Contains(promptSchema, "[SYSTEM INSTRUCTION: STRUCTURED JSON OUTPUT]") {
		t.Errorf("expected STRUCTURED JSON OUTPUT instruction in prompt, got: %q", promptSchema)
	}
	if !strings.Contains(promptSchema, `"required":["name","age"]`) {
		t.Errorf("expected compact schema JSON in prompt, got: %q", promptSchema)
	}

	// cleanJSONResponse strips ```json fences and surrounding prose
	rf := json.RawMessage(`{"type":"json_object"}`)
	fenced := "```json\n{\"name\":\"Alice\",\"age\":30}\n```"
	if got := cleanJSONResponse(fenced, rf); got != `{"name":"Alice","age":30}` {
		t.Errorf("cleanJSONResponse(fenced) = %q, want %q", got, `{"name":"Alice","age":30}`)
	}

	withProse := "Here is your JSON:\n```json\n{\"ok\":true}\n```\nHope that helps!"
	if got := cleanJSONResponse(withProse, rf); got != `{"ok":true}` {
		t.Errorf("cleanJSONResponse(withProse) = %q, want %q", got, `{"ok":true}`)
	}

	// No response_format leaves text untouched
	if got := cleanJSONResponse(fenced, nil); got != fenced {
		t.Errorf("cleanJSONResponse(nil rf) modified text: %q", got)
	}
}

func TestParseToolCallsUnclosedAndRepair(t *testing.T) {
	// 1. Unclosed ```tool_calls fence at EOF
	unclosed := "```tool_calls\n[{\"name\": \"write_file\", \"arguments\": {\"path\": \"main.py\", \"content\": \"print(1)\"}}]"
	calls, remaining, ok := parseToolCallsFromResponse(unclosed)
	if !ok || len(calls) != 1 {
		t.Fatalf("expected 1 tool call from unclosed fence, ok=%v len=%d", ok, len(calls))
	}
	if calls[0].Function.Name != "write_file" {
		t.Errorf("name = %q, want write_file", calls[0].Function.Name)
	}
	if remaining != "" {
		t.Errorf("remaining = %q, want empty string", remaining)
	}

	// 2. Unescaped quotes inside string value ("hello "world" ok")
	broken1 := "```tool_calls\n[{\"name\": \"write_file\", \"arguments\": {\"a\": \"hello \"world\" ok\"}}]\n```"
	calls1, rem1, ok1 := parseToolCallsFromResponse(broken1)
	if !ok1 || len(calls1) != 1 {
		t.Fatalf("expected repair for unescaped quotes (case 1), ok=%v len=%d", ok1, len(calls1))
	}
	if rem1 != "" {
		t.Errorf("rem1 = %q, want empty", rem1)
	}
	var args1 map[string]string
	if err := json.Unmarshal([]byte(calls1[0].Function.Arguments), &args1); err != nil {
		t.Fatalf("arguments not valid JSON: %v (%s)", err, calls1[0].Function.Arguments)
	}
	if args1["a"] != `hello "world" ok` {
		t.Errorf("args1[a] = %q, want %q", args1["a"], `hello "world" ok`)
	}

	// 3. Dropped single backslash inside large Python content string + unclosed fence
	broken2 := "```tool_calls\n[{\"name\": \"write_file\", \"arguments\": {\"a\": \"metrics = {\\n \\\"k1\\\": 1,\\n \"k2\\\": 2\\n}\"}}]"
	calls2, rem2, ok2 := parseToolCallsFromResponse(broken2)
	if !ok2 || len(calls2) != 1 {
		t.Fatalf("expected repair for dropped backslash (case 2), ok=%v len=%d", ok2, len(calls2))
	}
	if rem2 != "" {
		t.Errorf("rem2 = %q, want empty", rem2)
	}
	var args2 map[string]string
	if err := json.Unmarshal([]byte(calls2[0].Function.Arguments), &args2); err != nil {
		t.Fatalf("arguments2 not valid JSON: %v (%s)", err, calls2[0].Function.Arguments)
	}
	want2 := "metrics = {\n \"k1\": 1,\n \"k2\": 2\n}"
	if args2["a"] != want2 {
		t.Errorf("args2[a] = %q, want %q", args2["a"], want2)
	}

	// 4. Invalid Python regex escapes (\s, \d, \., \') inside execute_code "code" string
	brokenRegex := "```tool_calls\n[{\"name\": \"execute_code\", \"arguments\": {\"code\": \"import re\\nINC_RE = re.compile(r'^#\\s*include\\s*[<\\\"]([^>\\\"])+')\"}}]\n```"
	calls3, rem3, ok3 := parseToolCallsFromResponse(brokenRegex)
	if !ok3 || len(calls3) != 1 {
		t.Fatalf("expected repair for Python regex escapes, ok=%v len=%d", ok3, len(calls3))
	}
	if calls3[0].Function.Name != "execute_code" {
		t.Errorf("name = %q, want execute_code", calls3[0].Function.Name)
	}
	if rem3 != "" {
		t.Errorf("rem3 = %q, want empty", rem3)
	}
	var args3 map[string]string
	if err := json.Unmarshal([]byte(calls3[0].Function.Arguments), &args3); err != nil {
		t.Fatalf("arguments3 not valid JSON: %v (%s)", err, calls3[0].Function.Arguments)
	}
	want3 := "import re\nINC_RE = re.compile(r'^#\\s*include\\s*[<\"]([^>\"])+')"
	if args3["code"] != want3 {
		t.Errorf("args3[code] = %q, want %q", args3["code"], want3)
	}
}

func TestBuildChatPromptWithAnchorAndToolFooter(t *testing.T) {
	req := chatCompletionRequest{
		Model:          "gemini-4-neon",
		ConversationID: "c_keep|r_keep|rc_keep",
		Messages: []chatMessage{
			{Role: "user", Content: json.RawMessage(`"Earlier user turn"`)},
			{Role: "assistant", Content: json.RawMessage(`"Earlier assistant reply"`)},
			{Role: "user", Content: json.RawMessage(`"Cancelled turn"`)},
			{Role: "assistant", Content: json.RawMessage(`""`)},
			{Role: "user", Content: json.RawMessage(`"Latest user turn"`)},
		},
		Tools: []json.RawMessage{
			json.RawMessage(`{"type":"function","function":{"name":"terminal","parameters":{}}}`),
			json.RawMessage(`{"type":"function","function":{"name":"write_file","parameters":{}}}`),
		},
	}

	prompt, err := buildChatPromptWithAnchor(req, 1)
	if err != nil {
		t.Fatalf("buildChatPromptWithAnchor error: %v", err)
	}

	if strings.Contains(prompt, "Earlier user turn") || strings.Contains(prompt, "Earlier assistant reply") {
		t.Errorf("expected messages up to matchedIdx to be sliced off, got: %q", prompt)
	}
	if !strings.Contains(prompt, "Cancelled turn") || !strings.Contains(prompt, "Latest user turn") {
		t.Errorf("expected delta messages after matchedIdx to be present, got: %q", prompt)
	}
	if strings.Contains(prompt, "<|im_start|>assistant\n<|im_end|>") {
		t.Errorf("expected empty assistant placeholder to be skipped, got: %q", prompt)
	}

	latestPos := strings.Index(prompt, "Latest user turn")
	footerPos := strings.Index(prompt, "[Active Client Tools]")
	if footerPos < 0 {
		t.Fatalf("expected [Active Client Tools] footer in prompt, got: %q", prompt)
	}
	if footerPos <= latestPos {
		t.Errorf("expected [Active Client Tools] (%d) to appear after Latest user turn (%d)", footerPos, latestPos)
	}
	if !strings.Contains(prompt[footerPos:], "terminal, write_file") {
		t.Errorf("expected available tool names in footer, got: %q", prompt[footerPos:])
	}
	if !strings.HasSuffix(prompt, "<|im_start|>assistant\n") {
		t.Errorf("expected prompt to end with <|im_start|>assistant\\n, got: %q", prompt)
	}
}

func TestBuildChatPromptWithOptionsToolsAlreadyDeclared(t *testing.T) {
	req := chatCompletionRequest{
		Model:          "gemini-4-neon",
		ConversationID: "c_dedup|r_dedup|rc_dedup",
		Messages: []chatMessage{
			{Role: "user", Content: json.RawMessage(`"First turn"`)},
			{Role: "assistant", Content: json.RawMessage(`"First reply"`)},
			{Role: "user", Content: json.RawMessage(`"Follow-up turn"`)},
		},
		Tools: []json.RawMessage{
			json.RawMessage(`{"type":"function","function":{"name":"terminal","description":"Run shell command","parameters":{"type":"object","properties":{"command":{"type":"string"}}}}}`),
			json.RawMessage(`{"type":"function","function":{"name":"read_file","description":"Read a file","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}}`),
		},
	}

	// First declaration (toolsAlreadyDeclared = false): includes full schema + [Client Tools Protocol] + footer
	fullPrompt, err := buildChatPromptWithOptions(req, 1, false)
	if err != nil {
		t.Fatalf("buildChatPromptWithOptions(false) error: %v", err)
	}
	if !strings.Contains(fullPrompt, "[Client Tools Protocol]") {
		t.Errorf("expected [Client Tools Protocol] when toolsAlreadyDeclared=false, got: %q", fullPrompt)
	}
	if !strings.Contains(fullPrompt, `"description":"Run shell command"`) {
		t.Errorf("expected full tool JSON schema when toolsAlreadyDeclared=false, got: %q", fullPrompt)
	}
	if !strings.Contains(fullPrompt, "[Active Client Tools]") {
		t.Errorf("expected [Active Client Tools] footer when toolsAlreadyDeclared=false, got: %q", fullPrompt)
	}

	// Resumed turn (toolsAlreadyDeclared = true): omits full schema & protocol header, keeps delta + compact footer
	resumedPrompt, err := buildChatPromptWithOptions(req, 1, true)
	if err != nil {
		t.Fatalf("buildChatPromptWithOptions(true) error: %v", err)
	}
	if strings.Contains(resumedPrompt, "[Client Tools Protocol]") {
		t.Errorf("expected [Client Tools Protocol] to be omitted when toolsAlreadyDeclared=true, got: %q", resumedPrompt)
	}
	if strings.Contains(resumedPrompt, `"description":"Run shell command"`) {
		t.Errorf("expected full tool JSON schema to be omitted when toolsAlreadyDeclared=true, got: %q", resumedPrompt)
	}
	if strings.Contains(resumedPrompt, "First turn") {
		t.Errorf("expected earlier history to be sliced off, got: %q", resumedPrompt)
	}
	if !strings.Contains(resumedPrompt, "Follow-up turn") {
		t.Errorf("expected delta message in resumed prompt, got: %q", resumedPrompt)
	}
	if !strings.Contains(resumedPrompt, "[Active Client Tools]") {
		t.Errorf("expected [Active Client Tools] footer in resumed prompt, got: %q", resumedPrompt)
	}
	if !strings.Contains(resumedPrompt, "Available tools: terminal, read_file.") {
		t.Errorf("expected compact tool names in resumed footer, got: %q", resumedPrompt)
	}
}

func TestParseTagToolCallsAndSchema(t *testing.T) {
	tools := []json.RawMessage{
		json.RawMessage(`{"type":"function","function":{"name":"execute_code","parameters":{"type":"object","properties":{"code":{"type":"string"},"timeout":{"type":"integer"},"dry_run":{"type":"boolean"},"tags":{"type":"array"},"meta":{"type":"object"}}}}}`),
		json.RawMessage(`{"type":"function","function":{"name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}}`),
	}

	// 1. Raw Python with quotes, regex, newlines, and nested triple backticks using 4-backtick outer fence
	pyCode := "import re\nINC_RE = re.compile(r'^#\\s*include')\ndoc = '''\n```python\nprint(\"hi\")\n```\n'''\n"
	resp1 := "Running script now.\n[Call:execute_code]\n[Arg:code]\n````python\n" + pyCode + "\n````\n[/Arg]\n[Arg:timeout]\n```\n30\n```\n[/Arg]\n[Arg:dry_run]\n```\ntrue\n```\n[/Arg]\n[Arg:tags]\n```\n[\"a\",\"b\"]\n```\n[/Arg]\n[Arg:meta]\n```\n{\"k\":1}\n```\n[/Arg]\n[/Call]\n"

	calls, clean, ok := parseToolCallsWithSchema(resp1, tools)
	if !ok || len(calls) != 1 {
		t.Fatalf("expected 1 tag tool call, ok=%v len=%d", ok, len(calls))
	}
	if calls[0].Function.Name != "execute_code" {
		t.Errorf("name = %q, want execute_code", calls[0].Function.Name)
	}
	if clean != "Running script now." {
		t.Errorf("clean = %q, want %q", clean, "Running script now.")
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &args); err != nil {
		t.Fatalf("arguments JSON invalid: %v (%s)", err, calls[0].Function.Arguments)
	}
	if args["code"] != pyCode {
		t.Errorf("code mismatch:\ngot:  %q\nwant: %q", args["code"], pyCode)
	}
	if args["timeout"] != float64(30) {
		t.Errorf("timeout = %#v, want 30", args["timeout"])
	}
	if args["dry_run"] != true {
		t.Errorf("dry_run = %#v, want true", args["dry_run"])
	}
	if tags, ok := args["tags"].([]any); !ok || len(tags) != 2 {
		t.Errorf("tags = %#v, want [a b]", args["tags"])
	}
	if meta, ok := args["meta"].(map[string]any); !ok || meta["k"] != float64(1) {
		t.Errorf("meta = %#v, want {k:1}", args["meta"])
	}

	// 2. Multiple [Call:...] blocks + Markdown-escaped brackets \[Call:read_file\]
	resp2 := `\[Call:read_file\]` + "\n" + `\[Arg:path\]` + "\n```\nREADME.md\n```\n" + `\[/Arg\]` + "\n" + `\[/Call\]` +
		"\n[Call:read_file]\n[Arg:path]\n```\ngo.mod\n```\n[/Arg]\n[/Call]"
	calls2, clean2, ok2 := parseToolCallsWithSchema(resp2, tools)
	if !ok2 || len(calls2) != 2 {
		t.Fatalf("expected 2 tag tool calls, ok=%v len=%d", ok2, len(calls2))
	}
	if clean2 != "" {
		t.Errorf("clean2 = %q, want empty", clean2)
	}
	if calls2[0].Function.Arguments != `{"path":"README.md"}` {
		t.Errorf("calls2[0].Arguments = %q", calls2[0].Function.Arguments)
	}
	if calls2[1].Function.Arguments != `{"path":"go.mod"}` {
		t.Errorf("calls2[1].Arguments = %q", calls2[1].Function.Arguments)
	}
}

func TestParseFunctionCallsXML(t *testing.T) {
	tools := []json.RawMessage{
		json.RawMessage(`{"type":"function","function":{"name":"execute_code","parameters":{"type":"object","properties":{"code":{"type":"string"},"timeout":{"type":"integer"},"dry_run":{"type":"boolean"},"tags":{"type":"array"},"meta":{"type":"object"},"note":{"type":["string","null"]}}}}}`),
		json.RawMessage(`{"type":"function","function":{"name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"additionalProperties":true}}}`),
	}

	// 1. Verbatim backslashes, regexes (\s, \d+), multiline Python code, single-quoted attr, and multiple invokes
	pyCode := "import re\nPAT = re.compile(r'^\\s+\\d+\"quoted\"')\nprint(PAT)"
	resp := "Let me run this.\n<function_calls>\n" +
		"<invoke name=\"execute_code\">\n" +
		"<parameter name=\"code\">\n" + pyCode + "\n</parameter>\n" +
		"<parameter name='timeout'>30</parameter>\n" +
		"<parameter name=\"dry_run\">\ntrue\n</parameter>\n" +
		"<parameter name=\"tags\">[\"a\", \"b\"]</parameter>\n" +
		"<parameter name=\"meta\">{\"k\": 1}</parameter>\n" +
		"<parameter name=\"note\">plain text</parameter>\n" +
		"</invoke>\n" +
		"<invoke name=\"READ_FILE\">\n" +
		"<parameter name=\"path\">README.md</parameter>\n" +
		"<parameter name=\"extra_ok\">allowed because additionalProperties is true</parameter>\n" +
		"</invoke>\n" +
		"</function_calls>\nDone."

	calls, clean, ok := parseToolCallsWithSchema(resp, tools)
	if !ok || len(calls) != 2 {
		t.Fatalf("expected 2 XML tool calls, ok=%v len=%d", ok, len(calls))
	}
	if calls[0].Function.Name != "execute_code" {
		t.Errorf("calls[0].Name = %q, want execute_code", calls[0].Function.Name)
	}
	if calls[1].Function.Name != "read_file" {
		t.Errorf("calls[1].Name = %q, want snapped exact name read_file", calls[1].Function.Name)
	}
	if clean != "Let me run this.\n\nDone." {
		t.Errorf("clean = %q, want %q", clean, "Let me run this.\n\nDone.")
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &args); err != nil {
		t.Fatalf("invalid arguments JSON: %v (%s)", err, calls[0].Function.Arguments)
	}
	if args["code"] != pyCode {
		t.Errorf("code mismatch:\ngot:  %q\nwant: %q", args["code"], pyCode)
	}
	if args["timeout"] != float64(30) {
		t.Errorf("timeout = %#v, want 30", args["timeout"])
	}
	if args["dry_run"] != true {
		t.Errorf("dry_run = %#v, want true", args["dry_run"])
	}
	if tags, ok := args["tags"].([]any); !ok || len(tags) != 2 {
		t.Errorf("tags = %#v, want [a b]", args["tags"])
	}
	if meta, ok := args["meta"].(map[string]any); !ok || meta["k"] != float64(1) {
		t.Errorf("meta = %#v, want {k:1}", args["meta"])
	}

	// 2. Strip at most ONE leading and ONE trailing newline (preserve intentional blank lines)
	respNewlines := "<function_calls><invoke name=\"execute_code\"><parameter name=\"code\">\n\nline1\n\n</parameter></invoke></function_calls>"
	callsNL, _, okNL := parseToolCallsWithSchema(respNewlines, tools)
	if !okNL || len(callsNL) != 1 {
		t.Fatalf("expected 1 call for edge-newline test, ok=%v", okNL)
	}
	var argsNL map[string]string
	_ = json.Unmarshal([]byte(callsNL[0].Function.Arguments), &argsNL)
	if argsNL["code"] != "\nline1\n" {
		t.Errorf("code = %q, want %q (only one edge newline stripped)", argsNL["code"], "\nline1\n")
	}

	// 3. Rejections: duplicate parameter, undeclared parameter, unknown tool, invalid strict types
	rejectCases := []struct {
		name string
		body string
	}{
		{
			name: "duplicate parameter",
			body: `<function_calls><invoke name="execute_code"><parameter name="code">a</parameter><parameter name="code">b</parameter></invoke></function_calls>`,
		},
		{
			name: "undeclared parameter when additionalProperties not true",
			body: `<function_calls><invoke name="execute_code"><parameter name="code">a</parameter><parameter name="unknown_param">x</parameter></invoke></function_calls>`,
		},
		{
			name: "unknown tool name",
			body: `<function_calls><invoke name="nonexistent_tool"><parameter name="x">1</parameter></invoke></function_calls>`,
		},
		{
			name: "invalid object JSON",
			body: `<function_calls><invoke name="execute_code"><parameter name="meta">not-json</parameter></invoke></function_calls>`,
		},
		{
			name: "array passed to strict object",
			body: `<function_calls><invoke name="execute_code"><parameter name="meta">[1,2]</parameter></invoke></function_calls>`,
		},
		{
			name: "object passed to strict array",
			body: `<function_calls><invoke name="execute_code"><parameter name="tags">{"a":1}</parameter></invoke></function_calls>`,
		},
		{
			name: "string passed to strict integer",
			body: `<function_calls><invoke name="execute_code"><parameter name="timeout">"30"</parameter></invoke></function_calls>`,
		},
		{
			name: "unclosed function_calls with legacy Call tag inside must NOT fall back",
			body: "<function_calls><invoke name=\"execute_code\">\n[Call:execute_code]\n[Arg:code]\n```\nhi\n```\n[/Arg]\n[/Call]",
		},
	}

	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			gotCalls, gotClean, gotOK := parseToolCallsWithSchema(tc.body, tools)
			if gotOK || len(gotCalls) != 0 {
				t.Errorf("expected rejection, got ok=%v calls=%v", gotOK, gotCalls)
			}
			if gotClean != tc.body {
				t.Errorf("expected full reply left untouched as plain text, got %q", gotClean)
			}
		})
	}
}

func TestApplyPromptBudget(t *testing.T) {
	longMiddle := strings.Repeat("middle-content-", 30)
	req := chatCompletionRequest{
		Model: "gemini-4-neon",
		Messages: []chatMessage{
			{Role: "system", Content: json.RawMessage(`"SYS_KEEP"`)},
			{Role: "user", Content: json.RawMessage(`"FIRST_USER_KEEP"`)},
			{Role: "assistant", Content: json.RawMessage(`"` + longMiddle + `1"`)},
			{Role: "user", Content: json.RawMessage(`"` + longMiddle + `2"`)},
			{Role: "assistant", Content: json.RawMessage(`"` + longMiddle + `3"`)},
			{Role: "user", Content: json.RawMessage(`"LATEST_USER_KEEP"`)},
		},
	}

	fullPrompt, err := buildChatPrompt(req)
	if err != nil {
		t.Fatalf("buildChatPrompt error: %v", err)
	}

	// 1. action="error" returns HTTP 413
	_, errTooLarge := applyPromptBudget(req, -1, false, len(fullPrompt)-100, "error")
	if errTooLarge == nil {
		t.Fatal("expected error when max_prompt_action=error")
	}
	pe := asPluginError(errTooLarge)
	if pe.HTTPStatus != http.StatusRequestEntityTooLarge {
		t.Errorf("HTTPStatus = %d, want %d", pe.HTTPStatus, http.StatusRequestEntityTooLarge)
	}

	// 2. action="trim" preserves system + first user + latest user and inserts trim marker
	targetBudget := len(fullPrompt) - len(longMiddle)*2
	trimmed, err := applyPromptBudget(req, -1, false, targetBudget, "trim")
	if err != nil {
		t.Fatalf("applyPromptBudget trim error: %v", err)
	}
	if len(trimmed) > targetBudget {
		t.Errorf("trimmed length %d exceeds budget %d", len(trimmed), targetBudget)
	}
	if !strings.Contains(trimmed, "SYS_KEEP") || !strings.Contains(trimmed, "FIRST_USER_KEEP") || !strings.Contains(trimmed, "LATEST_USER_KEEP") {
		t.Errorf("expected head + latest messages to be preserved, got: %q", trimmed)
	}
	if !strings.Contains(trimmed, "earlier messages trimmed to fit context limit") {
		t.Errorf("expected trim marker in prompt, got: %q", trimmed)
	}
	if strings.Contains(trimmed, longMiddle+"1") {
		t.Errorf("expected oldest middle message to be dropped, got: %q", trimmed)
	}

	// 3. action="stage" returns prompt_context.txt attachment with transcript-only body and keeps full protocol suffix in main prompt
	reqWithTools := req
	reqWithTools.Tools = []json.RawMessage{
		json.RawMessage(`{"type":"function","function":{"name":"terminal","parameters":{}}}`),
	}
	fullWithTools, err := buildChatPrompt(reqWithTools)
	if err != nil {
		t.Fatalf("buildChatPrompt with tools error: %v", err)
	}
	handoff, staged, err := applyPromptBudgetWithStage(reqWithTools, -1, false, len(fullWithTools)-100, "stage")
	if err != nil {
		t.Fatalf("applyPromptBudgetWithStage stage error: %v", err)
	}
	if staged == nil {
		t.Fatal("expected staged uploadInput when action=stage")
	}
	if staged.Name != "prompt_context.txt" {
		t.Errorf("staged.Name = %q, want prompt_context.txt", staged.Name)
	}
	if staged.MimeType != "text/plain; charset=utf-8" {
		t.Errorf("staged.MimeType = %q, want text/plain; charset=utf-8", staged.MimeType)
	}
	stagedText := string(staged.Data)
	if !strings.Contains(stagedText, "SYS_KEEP") || !strings.Contains(stagedText, "FIRST_USER_KEEP") || !strings.Contains(stagedText, "LATEST_USER_KEEP") {
		t.Errorf("expected full transcript in staged prompt_context.txt, got: %q", stagedText)
	}
	if strings.Contains(stagedText, "[Client Tools Protocol]") || strings.Contains(stagedText, "[Active Client Tools]") {
		t.Errorf("expected staged transcript to omit protocol suffix, got: %q", stagedText)
	}
	if !strings.Contains(handoff, "prompt_context.txt") {
		t.Errorf("expected handoff prompt to reference prompt_context.txt, got: %q", handoff)
	}
	if !strings.Contains(handoff, "<|im_start|>system\n") || !strings.Contains(handoff, "[Client Tools Protocol]") || !strings.Contains(handoff, "[Active Client Tools]") || !strings.Contains(handoff, "Available tools: terminal.") {
		t.Errorf("expected full protocol suffix in staged handoff prompt, got: %q", handoff)
	}
	if !strings.HasSuffix(handoff, "<|im_start|>assistant\n") {
		t.Errorf("expected staged handoff prompt to end with <|im_start|>assistant\\n, got: %q", handoff)
	}
}

func TestToolChoiceAndStopSequences(t *testing.T) {
	tools := []json.RawMessage{
		json.RawMessage(`{"type":"function","function":{"name":"terminal","parameters":{}}}`),
	}

	// tool_choice: "none" suppresses tool instructions and footer
	reqNone := chatCompletionRequest{
		Model:      "gemini-4-neon",
		Messages:   []chatMessage{{Role: "user", Content: json.RawMessage(`"Hello"`)}},
		Tools:      tools,
		ToolChoice: "none",
	}
	promptNone, err := buildChatPrompt(reqNone)
	if err != nil {
		t.Fatalf("buildChatPrompt none: %v", err)
	}
	if strings.Contains(promptNone, "[Client Tools Protocol]") || strings.Contains(promptNone, "[Active Client Tools]") {
		t.Errorf("tool_choice=none should suppress tool instructions, got: %q", promptNone)
	}

	// tool_choice: "required"
	reqReq := chatCompletionRequest{
		Model:      "gemini-4-neon",
		Messages:   []chatMessage{{Role: "user", Content: json.RawMessage(`"Run it"`)}},
		Tools:      tools,
		ToolChoice: "required",
	}
	promptReq, err := buildChatPrompt(reqReq)
	if err != nil {
		t.Fatalf("buildChatPrompt required: %v", err)
	}
	if !strings.Contains(promptReq, "TOOL CHOICE REQUIRED: You MUST invoke at least one") {
		t.Errorf("expected required tool_choice instruction, got: %q", promptReq)
	}

	// tool_choice: explicit function object
	reqFn := chatCompletionRequest{
		Model:      "gemini-4-neon",
		Messages:   []chatMessage{{Role: "user", Content: json.RawMessage(`"Run it"`)}},
		Tools:      tools,
		ToolChoice: map[string]any{"type": "function", "function": map[string]any{"name": "terminal"}},
	}
	promptFn, err := buildChatPrompt(reqFn)
	if err != nil {
		t.Fatalf("buildChatPrompt function: %v", err)
	}
	if !strings.Contains(promptFn, `TOOL CHOICE REQUIRED: You MUST invoke the tool "terminal"`) {
		t.Errorf("expected forced tool_choice instruction, got: %q", promptFn)
	}

	// Stop sequence truncation (single string & array)
	if got := applyStopSequences("Hello world END trailing", json.RawMessage(`"END"`)); got != "Hello world " {
		t.Errorf("applyStopSequences(string) = %q, want %q", got, "Hello world ")
	}
	if got := applyStopSequences("line1\nSTOP2\nSTOP1", json.RawMessage(`["STOP1","STOP2"]`)); got != "line1\n" {
		t.Errorf("applyStopSequences(array) = %q, want %q", got, "line1\n")
	}
}

func TestBuildOpenAIResponse(t *testing.T) {
	payload, err := buildOpenAIResponse("gemini-auto", "Hello world", "Thinking...", "cid|rid|rcid", nil, map[string]int{"total_tokens": 10}, "stop")
	if err != nil {
		t.Fatalf("buildOpenAIResponse error: %v", err)
	}

	var resp map[string]any
	if err := json.Unmarshal(payload, &resp); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}

	if resp["model"] != "gemini-auto" {
		t.Errorf("model = %v, want %v", resp["model"], "gemini-auto")
	}
	choices := resp["choices"].([]any)
	choice := choices[0].(map[string]any)
	if choice["message"].(map[string]any)["content"] != "Hello world" {
		t.Error("content mismatch")
	}
	if choice["message"].(map[string]any)["reasoning_content"] != "Thinking..." {
		t.Error("reasoning_content mismatch")
	}
	if resp["conversation_id"] != "cid|rid|rcid" {
		t.Error("conversation_id mismatch")
	}
}

func TestBuildOpenAIStreamChunk(t *testing.T) {
	chunk, err := buildOpenAIStreamChunk("test-id", "gemini-auto", "Hello", "Thinking", "cid|rid|rcid", nil, "", true, 1234567890)
	if err != nil {
		t.Fatalf("buildOpenAIStreamChunk error: %v", err)
	}

	var chunkMap map[string]any
	if err := json.Unmarshal(chunk, &chunkMap); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}

	if chunkMap["model"] != "gemini-auto" {
		t.Errorf("model = %v, want %v", chunkMap["model"], "gemini-auto")
	}
	choices := chunkMap["choices"].([]any)
	choice := choices[0].(map[string]any)
	delta := choice["delta"].(map[string]any)
	if delta["content"] != "Hello" {
		t.Error("content delta mismatch")
	}
	if delta["reasoning_content"] != "Thinking" {
		t.Error("reasoning_content delta mismatch")
	}
	if delta["role"] != "assistant" {
		t.Error("delta.role should be 'assistant' on first chunk")
	}
	if chunkMap["conversation_id"] == "" {
		t.Error("conversation_id should be set on first chunk")
	}

	// Test final chunk with conversation_id and finish_reason
	finalChunk, err := buildOpenAIStreamChunk("test-id", "gemini-auto", "", "", "cid|rid|rcid", nil, "stop", false, 1234567890)
	if err != nil {
		t.Fatalf("buildOpenAIStreamChunk final error: %v", err)
	}
	var finalMap map[string]any
	if err := json.Unmarshal(finalChunk, &finalMap); err != nil {
		t.Fatalf("unmarshal final error: %v", err)
	}
	if finalMap["conversation_id"] != "cid|rid|rcid" {
		t.Error("conversation_id should be set on final chunk with finish_reason")
	}
	choices = finalMap["choices"].([]any)
	choice = choices[0].(map[string]any)
	if choice["finish_reason"] != "stop" {
		t.Error("finish_reason should be 'stop' on final chunk")
	}
	delta = choice["delta"].(map[string]any)
	if delta["role"] != nil {
		t.Error("delta.role should not be set on non-first chunk")
	}
}

func TestOpenAIToolCallsIndexConsistency(t *testing.T) {
	calls := []openAIToolCall{
		{
			ID:   "call_0",
			Type: "function",
			Function: openAIFunctionCallDesc{
				Name:      "get_weather",
				Arguments: `{"city":"Istanbul"}`,
			},
		},
		{
			ID:   "call_1",
			Type: "function",
			Function: openAIFunctionCallDesc{
				Name:      "get_time",
				Arguments: `{"tz":"Europe/Istanbul"}`,
			},
		},
	}

	// Non-streaming response: neither element should carry "index"
	nonStreamBytes, err := buildOpenAIResponse("gemini-auto", "", "", "", calls, nil, "tool_calls")
	if err != nil {
		t.Fatalf("buildOpenAIResponse error: %v", err)
	}
	var resp map[string]any
	if err := json.Unmarshal(nonStreamBytes, &resp); err != nil {
		t.Fatalf("unmarshal non-stream error: %v", err)
	}
	msg := resp["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
	nonStreamCalls := msg["tool_calls"].([]any)
	if len(nonStreamCalls) != 2 {
		t.Fatalf("non-stream tool_calls len = %d, want 2", len(nonStreamCalls))
	}
	for i, item := range nonStreamCalls {
		tc := item.(map[string]any)
		if _, hasIndex := tc["index"]; hasIndex {
			t.Errorf("non-stream tool_calls[%d] unexpectedly contains index: %v", i, tc["index"])
		}
	}

	// Streaming chunk: every element must carry "index" (0, 1, ...)
	streamBytes, err := buildOpenAIStreamChunk("chatcmpl-1", "gemini-auto", "", "", "", calls, "tool_calls", false, 1234567890)
	if err != nil {
		t.Fatalf("buildOpenAIStreamChunk error: %v", err)
	}
	var chunk map[string]any
	if err := json.Unmarshal(streamBytes, &chunk); err != nil {
		t.Fatalf("unmarshal stream chunk error: %v", err)
	}
	delta := chunk["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)
	streamCalls := delta["tool_calls"].([]any)
	if len(streamCalls) != 2 {
		t.Fatalf("stream tool_calls len = %d, want 2", len(streamCalls))
	}
	for i, item := range streamCalls {
		tc := item.(map[string]any)
		rawIdx, hasIndex := tc["index"]
		if !hasIndex {
			t.Fatalf("stream tool_calls[%d] missing index", i)
		}
		if idxFloat, ok := rawIdx.(float64); !ok || int(idxFloat) != i {
			t.Errorf("stream tool_calls[%d].index = %v, want %d", i, rawIdx, i)
		}
	}
}

func TestEstimateTokens(t *testing.T) {
	tests := []struct {
		name      string
		text      string
		minTokens int
		maxTokens int
	}{
		{
			name:      "ASCII text",
			text:      "Hello world",
			minTokens: 2,
			maxTokens: 4,
		},
		{
			name:      "CJK text",
			text:      "\u4f60\u597d\u4e16\u754c",
			minTokens: 4,
			maxTokens: 4,
		},
		{
			name:      "mixed",
			text:      "Hello \u4e16\u754c",
			minTokens: 3,
			maxTokens: 5,
		},
		{
			name:      "empty",
			text:      "",
			minTokens: 0,
			maxTokens: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tokens := estimateTokens(tt.text)
			if tokens < tt.minTokens || tokens > tt.maxTokens {
				t.Errorf("estimateTokens(%q) = %d, want between %d and %d", tt.text, tokens, tt.minTokens, tt.maxTokens)
			}
		})
	}
}

func TestIsCJKRune(t *testing.T) {
	tests := []struct {
		r        rune
		expected bool
	}{
		{'a', false},
		{'中', true},
		{'日', true},
		{'한', true},
		{'あ', true},
		{'ア', true},
		{'0', false},
	}

	for _, tt := range tests {
		result := isCJKRune(tt.r)
		if result != tt.expected {
			t.Errorf("isCJKRune(%c) = %v, want %v", tt.r, result, tt.expected)
		}
	}
}

func TestStripPromptTagHallucinations(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "plain_text_untouched",
			in:   "  Hello world  ",
			want: "  Hello world  ",
		},
		{
			name: "leaked_tool_block_at_end",
			in:   "Checking file.\n<|im_end|>\n<|im_start|>tool\n[Result:read_file]\npackage main\n",
			want: "Checking file.",
		},
		{
			name: "leaked_tool_block_followed_by_assistant",
			in:   "Checking file.\n<|im_end|>\n<|im_start|>tool\n[Result:read_file]\npackage main\n<|im_end|>\n<|im_start|>assistant\nFinal answer",
			want: "Checking file.\nFinal answer",
		},
		{
			name: "stray_im_markers_only",
			in:   "<|im_start|>assistant\nHello there<|im_end|>",
			want: "Hello there",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := stripPromptTagHallucinations(tt.in)
			if got != tt.want {
				t.Errorf("stripPromptTagHallucinations() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDiagnoseToolCallFailure(t *testing.T) {
	tools := []json.RawMessage{
		json.RawMessage(`{"type":"function","function":{"name":"send_message","parameters":{"type":"object","properties":{"Recipient":{"type":"string"},"count":{"type":"integer"}}}}}`),
	}
	openFC := "<function_calls>"
	closeFC := "</" + "function_calls>"
	closeInv := "</" + "invoke>"
	closeParm := "</" + "parameter>"

	tests := []struct {
		name        string
		text        string
		wantContain string
	}{
		{
			name:        "plain_text_no_failure",
			text:        "Hello, no tools needed.",
			wantContain: "",
		},
		{
			name:        "unclosed_function_calls",
			text:        openFC + `<invoke name="send_message"><parameter name="Recipient">abc` + closeParm + closeInv,
			wantContain: "Unclosed <function_calls>",
		},
		{
			name:        "unclosed_invoke",
			text:        openFC + `<invoke name="send_message"><parameter name="Recipient">abc` + closeParm + closeFC,
			wantContain: "Unclosed <invoke",
		},
		{
			name:        "unclosed_parameter",
			text:        openFC + `<invoke name="send_message"><parameter name="Recipient">abc` + closeInv + closeFC,
			wantContain: "Unclosed <parameter",
		},
		{
			name:        "unknown_tool_name",
			text:        openFC + `<invoke name="unknown_tool">` + closeInv + closeFC,
			wantContain: `Unknown tool "unknown_tool"`,
		},
		{
			name:        "malformed_parameter_tag",
			text:        openFC + `<invoke name="send_message"><Recipient>abc</Recipient>` + closeInv + closeFC,
			wantContain: "Malformed parameter tag",
		},
		{
			name:        "duplicate_parameter",
			text:        openFC + `<invoke name="send_message"><parameter name="Recipient">a` + closeParm + `<parameter name="Recipient">b` + closeParm + closeInv + closeFC,
			wantContain: `Duplicate parameter "Recipient"`,
		},
		{
			name:        "unknown_parameter",
			text:        openFC + `<invoke name="send_message"><parameter name="bogus">a` + closeParm + closeInv + closeFC,
			wantContain: `Unknown parameter "bogus"`,
		},
		{
			name:        "invalid_non_string_type",
			text:        openFC + `<invoke name="send_message"><parameter name="count">not-a-number` + closeParm + closeInv + closeFC,
			wantContain: `Invalid JSON value for non-string parameter "count"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := diagnoseToolCallFailure(tt.text, tools)
			if tt.wantContain == "" {
				if got != "" {
					t.Errorf("diagnoseToolCallFailure() = %q, want empty", got)
				}
				return
			}
			if !strings.Contains(got, tt.wantContain) {
				t.Errorf("diagnoseToolCallFailure() = %q, want substring %q", got, tt.wantContain)
			}
		})
	}
}
