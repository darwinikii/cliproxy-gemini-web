package main

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

func resetConvSessionCache() {
	convSessionMu.Lock()
	convSessionCache = make(map[string]convSessionEntry)
	cidToClientKey = make(map[string]string)
	cidToToolsHash = make(map[string]string)
	convSessionLoaded = true
	sessionCacheFileOverride = ""
	sessionCacheDisableDisk = true
	convSessionMu.Unlock()
}

func TestAutoSessionMultiTurnText(t *testing.T) {
	resetConvSessionCache()

	clientKey := "cookie:account-a"
	model := "gemini-4-neon"

	// Turn 1: user sends initial prompt, assistant replies with text
	turn1Messages := []chatMessage{
		{Role: "user", Content: json.RawMessage(`"Hello, remember the secret word: mango."`)},
	}
	storeAutoSession(clientKey, model, turn1Messages, "Got it! I will remember mango.", nil, "c_abc123", "r_def456", "rc_ghi789", "")

	// Turn 2: client sends full transcript without conversation_id
	turn2Messages := []chatMessage{
		{Role: "user", Content: json.RawMessage(`"Hello, remember the secret word: mango."`)},
		{Role: "assistant", Content: json.RawMessage(`"Got it! I will remember mango."`)},
		{Role: "user", Content: json.RawMessage(`"What was the secret word?"`)},
	}

	pinnedKey, meta, convID, matchedIdx, ok := lookupAutoSession(model, turn2Messages)
	if !ok {
		t.Fatal("expected Turn 2 to hit auto-session cache")
	}
	if matchedIdx != 1 {
		t.Errorf("matchedIdx = %d, want 1", matchedIdx)
	}
	if pinnedKey != clientKey {
		t.Errorf("pinnedKey = %q, want %q", pinnedKey, clientKey)
	}
	if len(meta) != 3 || meta[0] != "c_abc123" || meta[1] != "r_def456" || meta[2] != "rc_ghi789" {
		t.Errorf("unexpected metadata: %v", meta)
	}
	if convID != "c_abc123|r_def456|rc_ghi789" {
		t.Errorf("convID = %q, want %q", convID, "c_abc123|r_def456|rc_ghi789")
	}
}

func TestAutoSessionToolCallLoop(t *testing.T) {
	resetConvSessionCache()

	clientKey := "cookie:account-tool"
	model := "gemini-4-neon"

	// Turn 1: user asks for weather, assistant replies with tool_calls and empty content
	turn1Messages := []chatMessage{
		{Role: "user", Content: json.RawMessage(`"What is the weather in Istanbul?"`)},
	}
	toolCalls := []openAIToolCall{
		{
			Index: 0,
			ID:    "call_xyz123",
			Type:  "function",
			Function: openAIFunctionCallDesc{
				Name:      "get_weather",
				Arguments: `{"location":"Istanbul"}`,
			},
		},
	}
	storeAutoSession(clientKey, model, turn1Messages, "", toolCalls, "c_tool1", "r_tool2", "rc_tool3", "")

	// Turn 2: OpenAI client sends assistant message with content: null, pretty-printed tool_calls, and role: "tool" result
	turn2Messages := []chatMessage{
		{Role: "user", Content: json.RawMessage(`"What is the weather in Istanbul?"`)},
		{
			Role:      "assistant",
			Content:   json.RawMessage(`null`),
			ToolCalls: json.RawMessage(`[{"id": "call_xyz123", "type": "function", "function": {"name": "get_weather", "arguments": "{ \"location\": \"Istanbul\" }"}}]`),
		},
		{
			Role:       "tool",
			Name:       "get_weather",
			ToolCallID: "call_xyz123",
			Content:    json.RawMessage(`"22C and sunny"`),
		},
	}

	pinnedKey, meta, convID, matchedIdx, ok := lookupAutoSession(model, turn2Messages)
	if !ok {
		t.Fatal("expected tool-call Turn 2 to hit auto-session cache despite content: null and JSON formatting differences")
	}
	if matchedIdx != 1 {
		t.Errorf("matchedIdx = %d, want 1", matchedIdx)
	}
	if pinnedKey != clientKey {
		t.Errorf("pinnedKey = %q, want %q", pinnedKey, clientKey)
	}
	if len(meta) != 3 || meta[0] != "c_tool1" || meta[1] != "r_tool2" || meta[2] != "rc_tool3" {
		t.Errorf("unexpected metadata: %v", meta)
	}
	if convID != "c_tool1|r_tool2|rc_tool3" {
		t.Errorf("convID = %q, want %q", convID, "c_tool1|r_tool2|rc_tool3")
	}
}

func TestAutoSessionCrossAccountAffinity(t *testing.T) {
	resetConvSessionCache()

	model := "gemini-4-neon"
	turn1 := []chatMessage{
		{Role: "user", Content: json.RawMessage(`"Hi from Hermes"`)},
	}
	storeAutoSession("cookie:account-a", model, turn1, "Hello!", nil, "c_acctA", "r_1", "rc_1", "")

	// Turn 2 of the same chat arrives (even if round-robin picked account-b):
	// lookupAutoSession should return pinnedKey == "cookie:account-a".
	turn2 := []chatMessage{
		{Role: "user", Content: json.RawMessage(`"Hi from Hermes"`)},
		{Role: "assistant", Content: json.RawMessage(`"Hello!"`)},
		{Role: "user", Content: json.RawMessage(`"Follow up"`)},
	}
	pinnedKey, _, convID, matchedIdx, ok := lookupAutoSession(model, turn2)
	if !ok {
		t.Fatal("expected Turn 2 to hit auto-session cache")
	}
	if matchedIdx != 1 {
		t.Errorf("matchedIdx = %d, want 1", matchedIdx)
	}
	if pinnedKey != "cookie:account-a" {
		t.Errorf("pinnedKey = %q, want %q", pinnedKey, "cookie:account-a")
	}
	if convID != "c_acctA|r_1|rc_1" {
		t.Errorf("convID = %q, want %q", convID, "c_acctA|r_1|rc_1")
	}

	// Brand-new conversation should miss cache so round-robin rotates to account-b.
	newChat := []chatMessage{
		{Role: "user", Content: json.RawMessage(`"Start a completely new topic"`)},
	}
	if _, _, _, _, ok := lookupAutoSession(model, newChat); ok {
		t.Error("expected brand-new conversation to miss auto-session cache")
	}
}

func TestLookupClientKeyByCID(t *testing.T) {
	resetConvSessionCache()

	turn1 := []chatMessage{
		{Role: "user", Content: json.RawMessage(`"Ping"`)},
	}
	storeAutoSession("cookie:account-owner", "gemini-4-neon", turn1, "Pong", nil, "c_explicit99", "r_99", "rc_99", "")

	gotKey, ok := lookupClientKeyByCID("c_explicit99")
	if !ok {
		t.Fatal("expected lookupClientKeyByCID to find stored CID")
	}
	if gotKey != "cookie:account-owner" {
		t.Errorf("gotKey = %q, want %q", gotKey, "cookie:account-owner")
	}
	if _, ok := lookupClientKeyByCID("c_nonexistent"); ok {
		t.Error("expected unknown CID to return false")
	}
}

func TestAutoSessionHermesToolCallCanonicalization(t *testing.T) {
	resetConvSessionCache()

	clientKey := "cookie:account-hermes"
	model := "gemini-4-neon"

	// Turn 1: plugin emits tool_calls with index=1, unsorted nested keys, and raw UTF-8 Turkish chars
	turn1Messages := []chatMessage{
		{Role: "user", Content: json.RawMessage(`"Help with Devpost"`)},
	}
	toolCalls := []openAIToolCall{
		{
			Index: 1,
			ID:    "call_hermes_1",
			Type:  "function",
			Function: openAIFunctionCallDesc{
				Name:      "clarify",
				Arguments: `{"questions":[{"question":"Devpost girişi","choices":["A"]}]}`,
			},
		},
	}
	storeAutoSession(clientKey, model, turn1Messages, "", toolCalls, "c_hermes1", "r_hermes2", "rc_hermes3", "")

	// Turn 2: Hermes (Python json.dumps(sort_keys=True, ensure_ascii=True)) omits index,
	// sorts nested object keys alphabetically, and escapes non-ASCII UTF-8 as \u015f.
	turn2Messages := []chatMessage{
		{Role: "user", Content: json.RawMessage(`"Help with Devpost"`)},
		{
			Role:      "assistant",
			Content:   json.RawMessage(`null`),
			ToolCalls: json.RawMessage(`[{"id":"call_hermes_1","type":"function","function":{"name":"clarify","arguments":"{\"questions\":[{\"choices\":[\"A\"],\"question\":\"Devpost giri\\u015fi\"}]}"}}]`),
		},
		{
			Role:       "tool",
			Name:       "clarify",
			ToolCallID: "call_hermes_1",
			Content:    json.RawMessage(`"A"`),
		},
	}

	pinnedKey, meta, convID, matchedIdx, ok := lookupAutoSession(model, turn2Messages)
	if !ok {
		t.Fatal("expected Hermes Turn 2 to hit auto-session cache despite sorted keys, \\u015f escape, and omitted index")
	}
	if matchedIdx != 1 {
		t.Errorf("matchedIdx = %d, want 1", matchedIdx)
	}
	if pinnedKey != clientKey {
		t.Errorf("pinnedKey = %q, want %q", pinnedKey, clientKey)
	}
	if len(meta) != 3 || meta[0] != "c_hermes1" || meta[1] != "r_hermes2" || meta[2] != "rc_hermes3" {
		t.Errorf("unexpected metadata: %v", meta)
	}
	if convID != "c_hermes1|r_hermes2|rc_hermes3" {
		t.Errorf("convID = %q, want %q", convID, "c_hermes1|r_hermes2|rc_hermes3")
	}
}

func TestAutoSessionPersistenceAcrossRestart(t *testing.T) {
	cacheFile := filepath.Join(t.TempDir(), "sessions.json")

	convSessionMu.Lock()
	convSessionCache = make(map[string]convSessionEntry)
	cidToClientKey = make(map[string]string)
	cidToToolsHash = make(map[string]string)
	convSessionLoaded = true
	sessionCacheDisableDisk = false
	sessionCacheFileOverride = cacheFile
	convSessionMu.Unlock()
	t.Cleanup(resetConvSessionCache)

	turn1 := []chatMessage{
		{Role: "user", Content: json.RawMessage(`"Persist this chat"`)},
	}
	storeAutoSession("cookie:account-persist", "gemini-4-neon", turn1, "Persisted!", nil, "c_persist1", "r_persist2", "rc_persist3", "hash_persist_1")

	// Simulate plugin restart by wiping in-memory maps and clearing convSessionLoaded
	convSessionMu.Lock()
	convSessionCache = make(map[string]convSessionEntry)
	cidToClientKey = make(map[string]string)
	cidToToolsHash = make(map[string]string)
	convSessionLoaded = false
	convSessionMu.Unlock()

	turn2 := []chatMessage{
		{Role: "user", Content: json.RawMessage(`"Persist this chat"`)},
		{Role: "assistant", Content: json.RawMessage(`"Persisted!"`)},
		{Role: "user", Content: json.RawMessage(`"Still in same chat?"`)},
	}
	pinnedKey, _, convID, matchedIdx, ok := lookupAutoSession("gemini-4-neon", turn2)
	if !ok {
		t.Fatal("expected session to reload lazily from sessions.json after restart")
	}
	if matchedIdx != 1 {
		t.Errorf("matchedIdx = %d, want 1", matchedIdx)
	}
	if pinnedKey != "cookie:account-persist" {
		t.Errorf("pinnedKey = %q, want %q", pinnedKey, "cookie:account-persist")
	}
	if convID != "c_persist1|r_persist2|rc_persist3" {
		t.Errorf("convID = %q, want %q", convID, "c_persist1|r_persist2|rc_persist3")
	}
	if gotKey, ok := lookupClientKeyByCID("c_persist1"); !ok || gotKey != "cookie:account-persist" {
		t.Errorf("lookupClientKeyByCID after restart = (%q, %v), want (cookie:account-persist, true)", gotKey, ok)
	}
	if gotHash := lookupToolsHashByCID("c_persist1"); gotHash != "hash_persist_1" {
		t.Errorf("lookupToolsHashByCID after restart = %q, want %q", gotHash, "hash_persist_1")
	}
}

func TestAutoSessionBackwardScanAcrossCancelledTurn(t *testing.T) {
	resetConvSessionCache()

	clientKey := "cookie:account-cancel"
	model := "gemini-4-neon"

	// Turn 1 succeeds and stores at assistant index 1
	turn1 := []chatMessage{
		{Role: "user", Content: json.RawMessage(`"Start task"`)},
	}
	storeAutoSession(clientKey, model, turn1, "Task started.", nil, "c_keep", "r_keep", "rc_keep", "")

	// Turn 2 is cancelled mid-flight; client appends an empty assistant placeholder before Turn 3
	turn3 := []chatMessage{
		{Role: "user", Content: json.RawMessage(`"Start task"`)},
		{Role: "assistant", Content: json.RawMessage(`"Task started."`)},
		{Role: "user", Content: json.RawMessage(`"Cancelled request"`)},
		{Role: "assistant", Content: json.RawMessage(`""`)},
		{Role: "user", Content: json.RawMessage(`"Continue task"`)},
	}

	pinnedKey, _, convID, matchedIdx, ok := lookupAutoSession(model, turn3)
	if !ok {
		t.Fatal("expected backward scan to recover earlier assistant turn across cancelled placeholder")
	}
	if matchedIdx != 1 {
		t.Errorf("matchedIdx = %d, want 1", matchedIdx)
	}
	if pinnedKey != clientKey {
		t.Errorf("pinnedKey = %q, want %q", pinnedKey, clientKey)
	}
	if convID != "c_keep|r_keep|rc_keep" {
		t.Errorf("convID = %q, want %q", convID, "c_keep|r_keep|rc_keep")
	}
}

func TestAutoSessionToolCallEmptyStoredContentMatch(t *testing.T) {
	resetConvSessionCache()

	clientKey := "cookie:account-stream-tc"
	model := "gemini-4-neon"

	turn1 := []chatMessage{
		{Role: "user", Content: json.RawMessage(`"Run ls"`)},
	}
	toolCalls := []openAIToolCall{
		{
			Index: 0,
			ID:    "call_ls_1",
			Type:  "function",
			Function: openAIFunctionCallDesc{
				Name:      "terminal",
				Arguments: `{"command":"ls"}`,
			},
		},
	}
	// Streaming mode stores "" content when emitting tool_calls
	storeAutoSession(clientKey, model, turn1, "", toolCalls, "c_stream_tc", "r_tc", "rc_tc", "")

	turn2 := []chatMessage{
		{Role: "user", Content: json.RawMessage(`"Run ls"`)},
		{
			Role:      "assistant",
			Content:   json.RawMessage(`""`),
			ToolCalls: json.RawMessage(`[{"id":"call_ls_1","type":"function","function":{"name":"terminal","arguments":"{\"command\":\"ls\"}"}}]`),
		},
		{
			Role:       "tool",
			Name:       "terminal",
			ToolCallID: "call_ls_1",
			Content:    json.RawMessage(`"README.md"`),
		},
	}

	pinnedKey, _, convID, matchedIdx, ok := lookupAutoSession(model, turn2)
	if !ok {
		t.Fatal("expected tool-call turn with empty content to hit cache")
	}
	if matchedIdx != 1 {
		t.Errorf("matchedIdx = %d, want 1", matchedIdx)
	}
	if pinnedKey != clientKey {
		t.Errorf("pinnedKey = %q, want %q", pinnedKey, clientKey)
	}
	if convID != "c_stream_tc|r_tc|rc_tc" {
		t.Errorf("convID = %q, want %q", convID, "c_stream_tc|r_tc|rc_tc")
	}
}

func TestResolveSessionAffinityToolsAlreadyDeclared(t *testing.T) {
	resetConvSessionCache()

	clientKey := "cookie:account-tools-hash"
	model := "gemini-4-neon"
	cfg := pluginConfig{TemporaryChats: false}

	toolsV1 := []json.RawMessage{
		json.RawMessage(`{"type":"function","function":{"name":"terminal","parameters":{"type":"object","properties":{"command":{"type":"string"}}}}}`),
	}
	toolsV1Reformatted := []json.RawMessage{
		json.RawMessage(`{ "type": "function", "function": { "name": "terminal", "parameters": { "type": "object", "properties": { "command": { "type": "string" } } } } }`),
	}
	toolsV2 := []json.RawMessage{
		json.RawMessage(`{"type":"function","function":{"name":"terminal","parameters":{"type":"object","properties":{"command":{"type":"string"}}}}}`),
		json.RawMessage(`{"type":"function","function":{"name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}}`),
	}

	turn1 := []chatMessage{
		{Role: "user", Content: json.RawMessage(`"Check disk usage"`)},
	}
	storeAutoSession(clientKey, model, turn1, "Sure.", nil, "c_tools1", "r_1", "rc_1", toolsSpecHash(toolsV1))

	// Same tools (even with different JSON whitespace) via auto transcript affinity -> toolsAlreadyDeclared = true
	reqSame := chatCompletionRequest{
		Model: model,
		Messages: []chatMessage{
			{Role: "user", Content: json.RawMessage(`"Check disk usage"`)},
			{Role: "assistant", Content: json.RawMessage(`"Sure."`)},
			{Role: "user", Content: json.RawMessage(`"Now check memory"`)},
		},
		Tools: toolsV1Reformatted,
	}
	_, _, meta, matchedIdx, alreadyDeclared := resolveSessionAffinity(cfg, &reqSame, nil, clientKey, model)
	if len(meta) != 3 || matchedIdx != 1 {
		t.Fatalf("expected auto affinity match, got meta=%v matchedIdx=%d", meta, matchedIdx)
	}
	if !alreadyDeclared {
		t.Error("expected toolsAlreadyDeclared=true for identical tool schema in resumed session")
	}

	// Same tools via explicit ConversationID -> toolsAlreadyDeclared = true
	reqExplicit := chatCompletionRequest{
		Model:          model,
		ConversationID: "c_tools1|r_1|rc_1",
		Messages:       []chatMessage{{Role: "user", Content: json.RawMessage(`"Next step"`)}},
		Tools:          toolsV1,
	}
	_, _, _, _, alreadyDeclaredExplicit := resolveSessionAffinity(cfg, &reqExplicit, nil, clientKey, model)
	if !alreadyDeclaredExplicit {
		t.Error("expected toolsAlreadyDeclared=true for explicit conversation_id with matching tools hash")
	}

	// Modified tool list -> toolsAlreadyDeclared = false (so updated schemas are sent)
	reqChanged := chatCompletionRequest{
		Model: model,
		Messages: []chatMessage{
			{Role: "user", Content: json.RawMessage(`"Check disk usage"`)},
			{Role: "assistant", Content: json.RawMessage(`"Sure."`)},
			{Role: "user", Content: json.RawMessage(`"Now read file"`)},
		},
		Tools: toolsV2,
	}
	_, _, _, _, alreadyDeclaredChanged := resolveSessionAffinity(cfg, &reqChanged, nil, clientKey, model)
	if alreadyDeclaredChanged {
		t.Error("expected toolsAlreadyDeclared=false when tools list changes")
	}

	// tool_choice = "none" -> toolsAlreadyDeclared = false
	reqNone := chatCompletionRequest{
		Model:          model,
		ConversationID: "c_tools1|r_1|rc_1",
		Messages:       []chatMessage{{Role: "user", Content: json.RawMessage(`"Just chat"`)}},
		Tools:          toolsV1,
		ToolChoice:     "none",
	}
	_, _, _, _, alreadyDeclaredNone := resolveSessionAffinity(cfg, &reqNone, nil, clientKey, model)
	if alreadyDeclaredNone {
		t.Error("expected toolsAlreadyDeclared=false when tool_choice is none")
	}
}
