package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

type chatCompletionRequest struct {
	Model           string            `json:"model"`
	Messages        []chatMessage     `json:"messages"`
	Tools           []json.RawMessage `json:"tools,omitempty"`
	ToolChoice      any               `json:"tool_choice,omitempty"`
	Stream          bool              `json:"stream"`
	StreamOptions   streamOptions     `json:"stream_options,omitempty"`
	ReasoningEffort string            `json:"reasoning_effort,omitempty"`
	ResponseFormat  json.RawMessage   `json:"response_format,omitempty"`
	Stop            json.RawMessage   `json:"stop,omitempty"`
	ConversationID  string            `json:"conversation_id,omitempty"`
}

type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type chatMessage struct {
	Role       string          `json:"role"`
	Name       string          `json:"name,omitempty"`
	Content    json.RawMessage `json:"content"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
	ToolCalls  json.RawMessage `json:"tool_calls,omitempty"`
}

type openAIToolCall struct {
	Index    *int                   `json:"index,omitempty"`
	ID       string                 `json:"id"`
	Type     string                 `json:"type"`
	Function openAIFunctionCallDesc `json:"function"`
}

func intPtr(v int) *int {
	return &v
}

type openAIFunctionCallDesc struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type toolCallCandidate struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

func decodeChatRequest(raw []byte) (chatCompletionRequest, error) {
	var req chatCompletionRequest
	if len(raw) == 0 {
		return req, pError(errorCodeRequestScoped, "chat-completions payload is empty", http.StatusBadRequest)
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return req, pError(errorCodeRequestScoped, "invalid chat-completions JSON: "+err.Error(), http.StatusBadRequest)
	}
	if len(req.Messages) == 0 {
		return req, pError(errorCodeRequestScoped, "messages must contain at least one message", http.StatusBadRequest)
	}
	return req, nil
}

func buildChatPrompt(req chatCompletionRequest) (string, error) {
	return buildChatPromptWithOptions(req, -1, false)
}

func isEmptyAssistantPlaceholder(msg chatMessage) bool {
	if !strings.EqualFold(strings.TrimSpace(msg.Role), "assistant") {
		return false
	}
	return canonicalMessageContent(msg.Content) == "" && canonicalizeToolCalls(msg.ToolCalls) == ""
}

func buildChatPromptWithAnchor(req chatCompletionRequest, matchedIdx int) (string, error) {
	return buildChatPromptWithOptions(req, matchedIdx, false)
}

func escapeChatMLTokens(s string) string {
	if !strings.Contains(s, "<|im_") {
		return s
	}
	s = strings.ReplaceAll(s, "<|im_start|>", "&lt;|im_start|&gt;")
	s = strings.ReplaceAll(s, "<|im_end|>", "&lt;|im_end|&gt;")
	return s
}

func fenceForContent(s string) string {
	maxRun := 0
	run := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '`' {
			run++
			if run > maxRun {
				maxRun = run
			}
		} else {
			run = 0
		}
	}
	if maxRun < 3 {
		return "```"
	}
	return strings.Repeat("`", maxRun+1)
}

func collectToolNamesByID(messages []chatMessage) map[string]string {
	toolNameByID := make(map[string]string)
	for _, msg := range messages {
		if len(msg.ToolCalls) == 0 || string(msg.ToolCalls) == "null" || string(msg.ToolCalls) == "[]" {
			continue
		}
		var calls []struct {
			ID       string `json:"id"`
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		}
		if err := json.Unmarshal(msg.ToolCalls, &calls); err == nil {
			for _, tc := range calls {
				id := strings.TrimSpace(tc.ID)
				name := strings.TrimSpace(tc.Function.Name)
				if id != "" && name != "" {
					toolNameByID[id] = name
				}
			}
		}
	}
	return toolNameByID
}

func formatAssistantToolCallsAsXML(raw json.RawMessage, toolNameByID map[string]string) string {
	var calls []struct {
		ID       string `json:"id"`
		Function struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"function"`
	}
	if err := json.Unmarshal(raw, &calls); err != nil || len(calls) == 0 {
		return escapeChatMLTokens(compactJSON(string(raw)))
	}

	var b strings.Builder
	b.WriteString("<function_calls>\n")
	for _, tc := range calls {
		name := strings.TrimSpace(tc.Function.Name)
		if name == "" {
			continue
		}
		if id := strings.TrimSpace(tc.ID); id != "" && toolNameByID != nil {
			toolNameByID[id] = name
		}
		b.WriteString("<invoke name=\"")
		b.WriteString(escapeChatMLTokens(name))
		b.WriteString("\">\n")

		normArgs := normalizeArguments(tc.Function.Arguments)
		var argMap map[string]json.RawMessage
		if err := json.Unmarshal([]byte(normArgs), &argMap); err == nil {
			keys := make([]string, 0, len(argMap))
			for k := range argMap {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				rawVal := argMap[k]
				valStr := ""
				var decodedStr string
				if err := json.Unmarshal(rawVal, &decodedStr); err == nil {
					valStr = decodedStr
				} else {
					valStr = compactJSON(string(rawVal))
				}
				b.WriteString("<parameter name=\"")
				b.WriteString(escapeChatMLTokens(k))
				b.WriteString("\">")
				b.WriteString(escapeChatMLTokens(valStr))
				b.WriteString("</parameter>\n")
			}
		} else if strings.TrimSpace(normArgs) != "" && strings.TrimSpace(normArgs) != "{}" {
			b.WriteString("<parameter name=\"raw\">")
			b.WriteString(escapeChatMLTokens(normArgs))
			b.WriteString("</parameter>\n")
		}
		b.WriteString("</invoke>\n")
	}
	b.WriteString("</function_calls>")
	return b.String()
}

func buildPromptParts(req chatCompletionRequest, matchedIdx int, toolsAlreadyDeclared bool) (transcript string, suffix string, fastPath bool, err error) {
	toolNameByID := collectToolNamesByID(req.Messages)

	messages := req.Messages
	if req.ConversationID != "" {
		if matchedIdx >= 0 && matchedIdx < len(messages)-1 {
			messages = messages[matchedIdx+1:]
		} else {
			lastAssistantIdx := -1
			for i := len(messages) - 1; i >= 0; i-- {
				if strings.EqualFold(strings.TrimSpace(messages[i].Role), "assistant") {
					lastAssistantIdx = i
					break
				}
			}
			if lastAssistantIdx >= 0 && lastAssistantIdx < len(messages)-1 {
				messages = messages[lastAssistantIdx+1:]
			}
		}
		filtered := make([]chatMessage, 0, len(messages))
		for _, msg := range messages {
			if isEmptyAssistantPlaceholder(msg) {
				continue
			}
			filtered = append(filtered, msg)
		}
		messages = filtered
	}

	tcMode, tcForced := parseToolChoice(req.ToolChoice)
	toolsActive := len(req.Tools) > 0 && tcMode != "none"

	if req.ConversationID != "" && len(messages) == 1 && (strings.TrimSpace(messages[0].Role) == "" || strings.EqualFold(strings.TrimSpace(messages[0].Role), "user")) && !toolsActive && !hasJSONResponseFormat(req.ResponseFormat) && messages[0].ToolCallID == "" && len(messages[0].ToolCalls) == 0 {
		content, err := messageContent(messages[0].Content)
		if err != nil {
			return "", "", false, pError(errorCodeRequestScoped, fmt.Sprintf("message: %v", err), http.StatusBadRequest)
		}
		return content, "", true, nil
	}

	var suffixBuf strings.Builder
	if toolsActive {
		if !toolsAlreadyDeclared {
			writeToolInstructionWithChoice(&suffixBuf, req.Tools, tcMode, tcForced)
		}
		writeToolReminderFooterWithChoice(&suffixBuf, req.Tools, tcMode, tcForced)
	}
	if hasJSONResponseFormat(req.ResponseFormat) {
		writeResponseFormatInstruction(&suffixBuf, req.ResponseFormat)
	}
	suffix = strings.TrimSpace(suffixBuf.String())

	// Collect leading system/developer messages as plain text before ChatML blocks
	leadIdx := 0
	var leadingParts []string
	if req.ConversationID == "" && (len(messages) > 1 || suffix != "") {
		leadingParts = append(leadingParts, strings.TrimSpace(bridgePreamble(false)))
	}
	for leadIdx < len(messages) {
		role := strings.TrimSpace(strings.ToLower(messages[leadIdx].Role))
		if role != "system" && role != "developer" {
			break
		}
		content, err := messageContent(messages[leadIdx].Content)
		if err != nil {
			return "", "", false, pError(errorCodeRequestScoped, fmt.Sprintf("message %d: %v", leadIdx+1, err), http.StatusBadRequest)
		}
		if trimmed := strings.TrimSpace(escapeChatMLTokens(content)); trimmed != "" {
			leadingParts = append(leadingParts, trimmed)
		}
		leadIdx++
	}

	var b strings.Builder
	if len(leadingParts) > 0 {
		b.WriteString(strings.Join(leadingParts, "\n\n"))
		b.WriteString("\n\n")
	}

	for i := leadIdx; i < len(messages); i++ {
		msg := messages[i]
		role := strings.TrimSpace(strings.ToLower(msg.Role))
		if role == "" {
			role = "user"
		}
		content, err := messageContent(msg.Content)
		if err != nil {
			return "", "", false, pError(errorCodeRequestScoped, fmt.Sprintf("message %d: %v", i+1, err), http.StatusBadRequest)
		}
		escapedContent := escapeChatMLTokens(content)

		b.WriteString("<|im_start|>")
		b.WriteString(role)
		b.WriteByte('\n')

		if role == "tool" {
			toolName := strings.TrimSpace(msg.Name)
			if toolName == "" {
				toolName = toolNameByID[strings.TrimSpace(msg.ToolCallID)]
			}
			if toolName == "" {
				toolName = "tool"
			}
			b.WriteString("[Result:")
			b.WriteString(escapeChatMLTokens(toolName))
			b.WriteString("]\n")
			if strings.TrimSpace(escapedContent) == "" {
				b.WriteString("(completed with no output)\n")
			} else {
				fence := fenceForContent(escapedContent)
				b.WriteString(fence)
				b.WriteByte('\n')
				b.WriteString(escapedContent)
				if !strings.HasSuffix(escapedContent, "\n") {
					b.WriteByte('\n')
				}
				b.WriteString(fence)
				b.WriteByte('\n')
			}
			b.WriteString("[/Result]\n")
		} else {
			wroteBody := false
			if escapedContent != "" {
				b.WriteString(escapedContent)
				if !strings.HasSuffix(escapedContent, "\n") {
					b.WriteByte('\n')
				}
				wroteBody = true
			}
			if len(msg.ToolCalls) > 0 && string(msg.ToolCalls) != "null" && string(msg.ToolCalls) != "[]" {
				if wroteBody {
					b.WriteByte('\n')
				}
				b.WriteString(formatAssistantToolCallsAsXML(msg.ToolCalls, toolNameByID))
				b.WriteByte('\n')
			}
		}

		b.WriteString("<|im_end|>\n")
	}

	return b.String(), suffix, false, nil
}

func buildChatPromptWithOptions(req chatCompletionRequest, matchedIdx int, toolsAlreadyDeclared bool) (string, error) {
	transcript, suffix, fastPath, err := buildPromptParts(req, matchedIdx, toolsAlreadyDeclared)
	if err != nil {
		return "", err
	}
	if fastPath {
		return transcript, nil
	}

	var b strings.Builder
	b.WriteString(transcript)
	if suffix != "" {
		b.WriteString("<|im_start|>system\n")
		b.WriteString(suffix)
		b.WriteString("\n<|im_end|>\n")
	}
	b.WriteString("<|im_start|>assistant\n")
	return b.String(), nil
}

func applyPromptBudget(req chatCompletionRequest, matchedIdx int, toolsAlreadyDeclared bool, maxBytes int, action string) (string, error) {
	prompt, _, err := applyPromptBudgetWithStage(req, matchedIdx, toolsAlreadyDeclared, maxBytes, action)
	return prompt, err
}

func applyPromptBudgetWithStage(req chatCompletionRequest, matchedIdx int, toolsAlreadyDeclared bool, maxBytes int, action string) (string, *uploadInput, error) {
	prompt, err := buildChatPromptWithOptions(req, matchedIdx, toolsAlreadyDeclared)
	if err != nil {
		return "", nil, err
	}
	if maxBytes <= 0 || len(prompt) <= maxBytes {
		return prompt, nil, nil
	}

	act := strings.ToLower(strings.TrimSpace(action))
	if act == "upload" {
		act = "stage"
	}

	if act == "error" {
		return "", nil, pError(errorCodeRequestScoped, fmt.Sprintf("prompt size %d bytes exceeds max_prompt_bytes (%d)", len(prompt), maxBytes), http.StatusRequestEntityTooLarge)
	}

	if act == "stage" {
		transcript, suffix, _, err := buildPromptParts(req, matchedIdx, toolsAlreadyDeclared)
		if err != nil {
			return "", nil, err
		}
		staged := &uploadInput{
			Name:     "prompt_context.txt",
			MimeType: "text/plain; charset=utf-8",
			Data:     []byte(transcript),
		}
		var b strings.Builder
		b.WriteString("The full conversation transcript is attached in prompt_context.txt. Read prompt_context.txt completely and respond to the latest user request.\n")
		if suffix != "" {
			b.WriteString("<|im_start|>system\n")
			b.WriteString(suffix)
			b.WriteString("\n<|im_end|>\n")
		}
		b.WriteString("<|im_start|>assistant\n")
		return b.String(), staged, nil
	}

	if req.ConversationID != "" {
		return prompt, nil, nil
	}

	headEnd := 0
	for headEnd < len(req.Messages) {
		role := strings.ToLower(strings.TrimSpace(req.Messages[headEnd].Role))
		if role == "system" || role == "developer" {
			headEnd++
			continue
		}
		break
	}
	if headEnd < len(req.Messages) {
		role := strings.ToLower(strings.TrimSpace(req.Messages[headEnd].Role))
		if role == "" || role == "user" {
			headEnd++
		}
	}

	head := req.Messages[:headEnd]
	rest := req.Messages[headEnd:]
	if len(rest) <= 1 {
		return prompt, nil, nil
	}

	maxDrop := len(rest) - 1
	buildWithDrop := func(drop int) (string, error) {
		markerText := fmt.Sprintf("[... %d earlier messages trimmed to fit context limit ...]", drop)
		marker := chatMessage{
			Role:    "system",
			Content: json.RawMessage(fmt.Sprintf("%q", markerText)),
		}
		msgs := make([]chatMessage, 0, len(head)+1+len(rest)-drop)
		msgs = append(msgs, head...)
		msgs = append(msgs, marker)
		msgs = append(msgs, rest[drop:]...)
		trimmedReq := req
		trimmedReq.Messages = msgs
		return buildChatPromptWithOptions(trimmedReq, matchedIdx, toolsAlreadyDeclared)
	}

	bestPrompt := ""
	lo, hi := 1, maxDrop
	for lo <= hi {
		mid := lo + (hi-lo)/2
		cand, err := buildWithDrop(mid)
		if err != nil {
			return "", nil, err
		}
		if len(cand) <= maxBytes {
			bestPrompt = cand
			hi = mid - 1
		} else {
			lo = mid + 1
		}
	}
	if bestPrompt != "" {
		return bestPrompt, nil, nil
	}
	trimmed, err := buildWithDrop(maxDrop)
	return trimmed, nil, err
}

func parseToolChoice(raw any) (mode string, forcedName string) {
	switch v := raw.(type) {
	case string:
		m := strings.ToLower(strings.TrimSpace(v))
		if m == "none" || m == "required" || m == "auto" {
			return m, ""
		}
	case map[string]any:
		if fn, ok := v["function"].(map[string]any); ok {
			if name, ok := fn["name"].(string); ok && strings.TrimSpace(name) != "" {
				return "function", strings.TrimSpace(name)
			}
		}
		if name, ok := v["name"].(string); ok && strings.TrimSpace(name) != "" {
			return "function", strings.TrimSpace(name)
		}
	}
	return "auto", ""
}

func parseStopSequences(raw json.RawMessage) []string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var single string
	if err := json.Unmarshal([]byte(trimmed), &single); err == nil {
		if single != "" {
			return []string{single}
		}
		return nil
	}
	var list []string
	if err := json.Unmarshal([]byte(trimmed), &list); err == nil {
		out := make([]string, 0, len(list))
		for _, s := range list {
			if s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func applyStopSequences(text string, rawStop json.RawMessage) string {
	stops := parseStopSequences(rawStop)
	if len(stops) == 0 || text == "" {
		return text
	}
	minIdx := -1
	for _, stop := range stops {
		if idx := strings.Index(text, stop); idx >= 0 {
			if minIdx < 0 || idx < minIdx {
				minIdx = idx
			}
		}
	}
	if minIdx >= 0 {
		return text[:minIdx]
	}
	return text
}

const bridgePreambleText = "You are answering a request forwarded through an OpenAI-compatible chat-completions bridge to the Gemini Web API.\n" +
	"Follow the system and developer instructions in the conversation below, then answer the latest user request. Return only the assistant response.\n\n"

func bridgePreamble(staged bool) string {
	return bridgePreambleText
}

func writeToolInstruction(b *strings.Builder, tools []json.RawMessage) {
	writeToolInstructionWithChoice(b, tools, "auto", "")
}

func writeToolInstructionWithChoice(b *strings.Builder, tools []json.RawMessage, tcMode, tcForced string) {
	b.WriteString("[Client Tools Protocol]\n")
	b.WriteString("The client host provides and executes the tools listed below whenever you emit a <function_calls> block. You do not execute commands or access local resources yourself; the client runs each tool call on your behalf and returns the output in the next message. Client-side tools have NO per-turn or per-session call limit. NEVER claim external command or terminal tools are disabled by the system.\n")
	b.WriteString("ONLY call tools explicitly declared in the list below; NEVER invent or guess unlisted tool names.\n")
	b.WriteString("Available client tool definitions:\n")
	for _, tool := range tools {
		b.WriteString(compactJSON(string(tool)))
		b.WriteByte('\n')
	}
	if names := toolNamesFromSpecs(tools); len(names) > 0 {
		b.WriteString("\nCall tools by these exact names (case-sensitive): ")
		b.WriteString(strings.Join(names, ", "))
		b.WriteString("\n")
	}
	switch tcMode {
	case "required":
		b.WriteString("\nTOOL CHOICE REQUIRED: You MUST invoke at least one of the provided tools in this turn.\n")
	case "function":
		b.WriteString("\nTOOL CHOICE REQUIRED: You MUST invoke the tool \"" + tcForced + "\" in this turn.\n")
	default:
		b.WriteString("\nWhenever a provided tool matches the user's request or the user asks to use a tool, invoke that tool instead of answering from memory or asking the user to run commands manually.\n")
	}
	b.WriteString("To call a tool, use this exact XML format (multiple <invoke> blocks inside <function_calls> are allowed):\n")
	b.WriteString("<function_calls>\n<invoke name=\"tool_name\">\n<parameter name=\"param_name\">raw value here</parameter>\n</invoke>\n</function_calls>\n")
	b.WriteString("Write string parameter values verbatim inside <parameter name=\"...\">...</parameter> with NO JSON escaping (backslashes, regexes like \\s, quotes, and multiline code go verbatim). For structured JSON parameters (objects, arrays, numbers, booleans), write valid JSON inside <parameter>.\n")
	b.WriteString("If no tool call is needed, provide your regular assistant response without any <function_calls> block.\n\n")
}

func writeToolReminderFooter(b *strings.Builder, tools []json.RawMessage) {
	writeToolReminderFooterWithChoice(b, tools, "auto", "")
}

func writeToolReminderFooterWithChoice(b *strings.Builder, tools []json.RawMessage, tcMode, tcForced string) {
	b.WriteString("\n[Active Client Tools]\n")
	b.WriteString("Client-side tools are active for this turn. Client-side tools have NO per-turn or per-session call limit. NEVER claim external command or terminal tools are disabled by the system. NEVER claim a tool limit was reached and NEVER ask the user to say \"continue\" or \"devam et\" — execute requested actions immediately via <function_calls><invoke name=\"...\"><parameter name=\"...\">...</parameter></invoke></function_calls>.")
	if names := toolNamesFromSpecs(tools); len(names) > 0 {
		b.WriteString(" Available tools: ")
		b.WriteString(strings.Join(names, ", "))
		b.WriteByte('.')
	}
	switch tcMode {
	case "required":
		b.WriteString(" You MUST call a tool using <function_calls><invoke name=\"tool_name\"><parameter name=\"param\">...</parameter></invoke></function_calls>.\n")
	case "function":
		b.WriteString(" You MUST call \"" + tcForced + "\" using <function_calls><invoke name=\"" + tcForced + "\"><parameter name=\"param\">...</parameter></invoke></function_calls>.\n")
	default:
		b.WriteString(" If a tool is needed, reply with <function_calls><invoke name=\"tool_name\"><parameter name=\"param\">...</parameter></invoke></function_calls>.\n")
	}
}

func parseResponseFormat(rf json.RawMessage) (rfType, schemaName, schemaJSON string) {
	trimmed := strings.TrimSpace(string(rf))
	if trimmed == "" || trimmed == "null" {
		return "", "", ""
	}
	var parsed struct {
		Type       string `json:"type"`
		JSONSchema *struct {
			Name   string          `json:"name"`
			Schema json.RawMessage `json:"schema"`
		} `json:"json_schema"`
	}
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return "", "", ""
	}
	rfType = strings.ToLower(strings.TrimSpace(parsed.Type))
	if parsed.JSONSchema != nil {
		schemaName = strings.TrimSpace(parsed.JSONSchema.Name)
		if rawSchema := strings.TrimSpace(string(parsed.JSONSchema.Schema)); rawSchema != "" && rawSchema != "null" {
			schemaJSON = compactJSON(rawSchema)
		}
	}
	return rfType, schemaName, schemaJSON
}

func hasJSONResponseFormat(rf json.RawMessage) bool {
	rfType, _, _ := parseResponseFormat(rf)
	return rfType == "json_object" || rfType == "json_schema"
}

func writeResponseFormatInstruction(b *strings.Builder, rf json.RawMessage) {
	rfType, _, schemaJSON := parseResponseFormat(rf)
	switch rfType {
	case "json_object":
		b.WriteString("[SYSTEM INSTRUCTION: JSON OUTPUT]\n")
		b.WriteString("Return ONLY a single valid JSON object with no markdown code fences (no ```json) and no surrounding prose.\n\n")
	case "json_schema":
		b.WriteString("[SYSTEM INSTRUCTION: STRUCTURED JSON OUTPUT]\n")
		b.WriteString("Return ONLY valid JSON conforming strictly to this JSON Schema (exact property names and types, no markdown code fences, no surrounding prose):\n")
		if schemaJSON != "" {
			b.WriteString(schemaJSON)
			b.WriteByte('\n')
		}
		b.WriteByte('\n')
	}
}

func cleanJSONResponse(text string, rf json.RawMessage) string {
	if !hasJSONResponseFormat(rf) {
		return text
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || json.Valid([]byte(trimmed)) {
		return trimmed
	}

	candidate := trimmed
	if strings.HasPrefix(candidate, "```") {
		if nl := strings.IndexByte(candidate, '\n'); nl >= 0 {
			candidate = candidate[nl+1:]
		} else {
			candidate = strings.TrimPrefix(candidate, "```json")
			candidate = strings.TrimPrefix(candidate, "```")
		}
		candidate = strings.TrimSpace(candidate)
		if strings.HasSuffix(candidate, "```") {
			candidate = strings.TrimSpace(strings.TrimSuffix(candidate, "```"))
		}
		if json.Valid([]byte(candidate)) {
			return candidate
		}
	}

	if idx := strings.IndexAny(candidate, "{["); idx >= 0 {
		if end := jsonValueEnd(candidate, idx); end > idx {
			extracted := strings.TrimSpace(candidate[idx:end])
			if json.Valid([]byte(extracted)) {
				return extracted
			}
		}
	}
	return trimmed
}

func toolNamesFromSpecs(tools []json.RawMessage) []string {
	names := make([]string, 0, len(tools))
	for _, raw := range tools {
		var tool struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		}
		if err := json.Unmarshal(raw, &tool); err == nil && strings.TrimSpace(tool.Function.Name) != "" {
			names = append(names, tool.Function.Name)
		}
	}
	return names
}

func messageContent(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}

	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, nil
	}

	var blocks []map[string]any
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return "", fmt.Errorf("content must be a string or an array of content blocks")
	}

	var parts []string
	for _, block := range blocks {
		kind, _ := block["type"].(string)
		switch kind {
		case "text", "input_text", "output_text", "":
			if text, ok := block["text"].(string); ok && text != "" {
				parts = append(parts, text)
			}
		case "image_url", "input_image", "image":
			imgURL := ""
			if imgMap, ok := block["image_url"].(map[string]any); ok {
				imgURL, _ = imgMap["url"].(string)
			} else if srcMap, ok := block["source"].(map[string]any); ok {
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

			if imgURL != "" {
				parts = append(parts, fmt.Sprintf("[Attached image: %s (inspect this image to answer the request)]", imgURL))
			}
		default:
			if text, ok := block["text"].(string); ok && text != "" {
				parts = append(parts, text)
			}
		}
	}
	return strings.Join(parts, "\n"), nil
}

func compactJSON(s string) string {
	var out bytes.Buffer
	if json.Compact(&out, []byte(s)) == nil && out.Len() > 0 {
		return out.String()
	}
	return s
}

func normalizeArguments(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return "{}"
	}
	if strings.HasPrefix(trimmed, "\"") {
		var inner string
		if err := json.Unmarshal(raw, &inner); err == nil {
			unquoted := strings.TrimSpace(inner)
			if unquoted == "" || unquoted == "null" {
				return "{}"
			}
			if json.Valid([]byte(unquoted)) {
				return compactJSON(unquoted)
			}
		}
	}
	if json.Valid([]byte(trimmed)) {
		return compactJSON(trimmed)
	}
	return trimmed
}

func findClosingFence(body string, start int) int {
	// Skip the opening fence at start position
	searchStart := start
	if strings.HasPrefix(body[start:], "```") {
		searchStart = start + 3
	}
	if idx := strings.LastIndex(body[searchStart:], "\n```"); idx >= 0 {
		return searchStart + idx
	}
	if idx := strings.LastIndex(body[searchStart:], "```"); idx >= 0 {
		return searchStart + idx
	}
	return -1
}

func payloadAfterFence(text string, start int) string {
	body := text[start:]
	brace := strings.IndexAny(body, "[{")
	fence := strings.Index(body, "```")
	if fence >= 0 && (brace < 0 || fence < brace) {
		return ""
	}
	if brace >= 0 {
		if end := jsonValueEnd(body, brace); end > 0 {
			return strings.TrimSpace(body[brace:end])
		}
		if closeFence := findClosingFence(body, brace); closeFence > brace {
			return strings.TrimSpace(body[brace:closeFence])
		}
		return strings.TrimSpace(body[brace:])
	}
	return ""
}

func jsonValueEnd(s string, start int) int {
	if start < 0 || start >= len(s) {
		return -1
	}
	var open, close byte
	switch s[start] {
	case '{':
		open, close = '{', '}'
	case '[':
		open, close = '[', ']'
	default:
		return -1
	}
	depth := 0
	inString := false
	escaped := false
	for i := start; i < len(s); i++ {
		c := s[i]
		if inString {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case open:
			depth++
		case close:
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}

func fullFenceBody(text string, start int) string {
	body := text[start:]
	brace := strings.IndexAny(body, "[{")
	if brace < 0 {
		return ""
	}
	if closeFence := findClosingFence(body, brace); closeFence > brace {
		return strings.TrimSpace(body[brace:closeFence])
	}
	return strings.TrimSpace(body[brace:])
}

func fencedToolCallPayloads(text string) []string {
	var out []string
	add := func(payload string) {
		payload = strings.TrimSpace(payload)
		if payload == "" {
			return
		}
		for _, existing := range out {
			if existing == payload {
				return
			}
		}
		out = append(out, payload)
	}
	addFence := func(after int) {
		p := payloadAfterFence(text, after)
		add(p)
		if p == "" || !json.Valid([]byte(p)) {
			add(fullFenceBody(text, after))
		}
	}
	// Match "```json" and "```tool_calls" anywhere in text, including unclosed fences at EOF
	if idx := strings.Index(text, "```json"); idx >= 0 {
		addFence(idx + len("```json"))
	}
	if idx := strings.Index(text, "```tool_calls"); idx >= 0 {
		addFence(idx + len("```tool_calls"))
	}
	return out
}

func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func isValidUnicodeEscape(raw string, uIdx int) bool {
	return uIdx+4 < len(raw) &&
		isHexDigit(raw[uIdx+1]) &&
		isHexDigit(raw[uIdx+2]) &&
		isHexDigit(raw[uIdx+3]) &&
		isHexDigit(raw[uIdx+4])
}

func repairToolCallJSON(raw string) string {
	var b strings.Builder
	b.Grow(len(raw) + 32)
	inString := false

	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if !inString {
			b.WriteByte(c)
			if c == '"' {
				inString = true
			}
			continue
		}
		if c == '\\' {
			if i+1 >= len(raw) {
				b.WriteString(`\\`)
				continue
			}
			next := raw[i+1]
			valid := next == '"' || next == '\\' || next == '/' ||
				next == 'b' || next == 'f' || next == 'n' || next == 'r' || next == 't' ||
				(next == 'u' && isValidUnicodeEscape(raw, i+1))
			if valid {
				b.WriteByte('\\')
				b.WriteByte(next)
			} else {
				b.WriteString(`\\`)
				b.WriteByte(next)
			}
			i++
			continue
		}
		switch c {
		case '\n':
			b.WriteString(`\n`)
			continue
		case '\r':
			b.WriteString(`\r`)
			continue
		case '\t':
			b.WriteString(`\t`)
			continue
		}
		if c == '"' {
			j := i + 1
			for j < len(raw) && (raw[j] == ' ' || raw[j] == '\t' || raw[j] == '\r' || raw[j] == '\n') {
				j++
			}
			if j >= len(raw) || raw[j] == ':' || raw[j] == ',' || raw[j] == '}' || raw[j] == ']' {
				b.WriteByte('"')
				inString = false
			} else {
				b.WriteString(`\"`)
			}
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

func unmarshalToolCallCandidates(block string) ([]toolCallCandidate, bool) {
	var arr []toolCallCandidate
	if err := json.Unmarshal([]byte(block), &arr); err == nil && hasNamedToolCandidate(arr) {
		return arr, true
	}
	var single toolCallCandidate
	if err := json.Unmarshal([]byte(block), &single); err == nil && strings.TrimSpace(single.Name) != "" {
		return []toolCallCandidate{single}, true
	}
	return nil, false
}

func tryUnmarshalToolCalls(block string) ([]toolCallCandidate, bool) {
	if candidates, ok := unmarshalToolCallCandidates(block); ok {
		return candidates, true
	}
	repaired := repairToolCallJSON(block)
	if repaired != block {
		if candidates, ok := unmarshalToolCallCandidates(repaired); ok {
			return candidates, true
		}
	}
	return nil, false
}

func hasNamedToolCandidate(candidates []toolCallCandidate) bool {
	for _, c := range candidates {
		if strings.TrimSpace(c.Name) != "" {
			return true
		}
	}
	return false
}

func toolParamTypes(tools []json.RawMessage) map[string]map[string]string {
	result := make(map[string]map[string]string, len(tools))
	for _, raw := range tools {
		var spec struct {
			Function struct {
				Name       string `json:"name"`
				Parameters struct {
					Properties map[string]struct {
						Type string `json:"type"`
					} `json:"properties"`
				} `json:"parameters"`
			} `json:"function"`
		}
		if err := json.Unmarshal(raw, &spec); err != nil || strings.TrimSpace(spec.Function.Name) == "" {
			continue
		}
		props := make(map[string]string, len(spec.Function.Parameters.Properties))
		for k, v := range spec.Function.Parameters.Properties {
			props[k] = strings.ToLower(strings.TrimSpace(v.Type))
		}
		result[strings.TrimSpace(spec.Function.Name)] = props
	}
	return result
}

func matchTagPrefix(s string, pos int, tag string) (int, bool) {
	if strings.HasPrefix(s[pos:], "["+tag) {
		return pos + 1 + len(tag), true
	}
	if strings.HasPrefix(s[pos:], `\[`+tag) {
		return pos + 2 + len(tag), true
	}
	return 0, false
}

func matchClosingTag(s string, pos int, name string) (int, bool) {
	c1 := "[/" + name + "]"
	if strings.HasPrefix(s[pos:], c1) {
		return pos + len(c1), true
	}
	c2 := `\[/` + name + `\]`
	if strings.HasPrefix(s[pos:], c2) {
		return pos + len(c2), true
	}
	c3 := `\[/` + name + "]"
	if strings.HasPrefix(s[pos:], c3) {
		return pos + len(c3), true
	}
	c4 := "[/" + name + `\]`
	if strings.HasPrefix(s[pos:], c4) {
		return pos + len(c4), true
	}
	return 0, false
}

func readTagHeaderValue(s string, pos int) (value string, end int, ok bool) {
	for i := pos; i < len(s); i++ {
		if s[i] == '\n' || s[i] == '\r' {
			return "", 0, false
		}
		if s[i] == '\\' && i+1 < len(s) && s[i+1] == ']' {
			return strings.TrimSpace(s[pos:i]), i + 2, true
		}
		if s[i] == ']' {
			return strings.TrimSpace(s[pos:i]), i + 1, true
		}
	}
	return "", 0, false
}

func countBackticks(s string, pos int) int {
	n := 0
	for pos+n < len(s) && s[pos+n] == '`' {
		n++
	}
	return n
}

func isLineStart(s string, pos int) bool {
	if pos == 0 {
		return true
	}
	i := pos - 1
	for i >= 0 && (s[i] == ' ' || s[i] == '\t') {
		i--
	}
	return i < 0 || s[i] == '\n'
}

func findTagCloseRespectingFences(s string, start int, tagName string) (bodyEnd int, afterClose int, ok bool) {
	fenceLen := 0
	for i := start; i < len(s); {
		if isLineStart(s, i) && s[i] == '`' {
			n := countBackticks(s, i)
			if n >= 3 {
				if fenceLen == 0 {
					fenceLen = n
				} else if n >= fenceLen {
					// Closing fence must only have optional trailing horizontal whitespace on its line
					j := i + n
					for j < len(s) && (s[j] == ' ' || s[j] == '\t' || s[j] == '\r') {
						j++
					}
					if j >= len(s) || s[j] == '\n' {
						fenceLen = 0
					}
				}
				i += n
				continue
			}
		}
		if fenceLen == 0 {
			if endPos, matched := matchClosingTag(s, i, tagName); matched {
				return i, endPos, true
			}
		}
		i++
	}
	return 0, 0, false
}

func stripArgFence(raw string) string {
	// Trim leading blank lines / spaces before opening fence
	s := strings.TrimLeft(raw, " \t\r\n")
	if n := countBackticks(s, 0); n >= 3 {
		// Advance past opening fence + optional language tag on the first line
		nl := strings.IndexByte(s[n:], '\n')
		if nl < 0 {
			return ""
		}
		inner := s[n+nl+1:]
		// Find matching closing fence (run of >= n backticks at start of a line)
		for i := len(inner) - n; i >= 0; i-- {
			if inner[i] != '`' {
				continue
			}
			// Find start of this backtick run
			runStart := i
			for runStart > 0 && inner[runStart-1] == '`' {
				runStart--
			}
			runLen := countBackticks(inner, runStart)
			if runLen >= n && isLineStart(inner, runStart) {
				afterRun := strings.TrimSpace(inner[runStart+runLen:])
				if afterRun == "" {
					val := inner[:runStart]
					// Trim trailing horizontal spaces before the closing fence if indented
					val = strings.TrimRight(val, " \t")
					// Remove the single newline immediately preceding the closing fence
					if strings.HasSuffix(val, "\r\n") {
						val = val[:len(val)-2]
					} else if strings.HasSuffix(val, "\n") {
						val = val[:len(val)-1]
					}
					return val
				}
			}
			i = runStart
		}
		// Unclosed fence fallback: strip single trailing newline
		val := strings.TrimRight(inner, "\r\n")
		return val
	}
	return strings.TrimSpace(raw)
}

func coerceArgValue(rawVal, schemaType string) any {
	if schemaType == "string" {
		return rawVal
	}
	trimmed := strings.TrimSpace(rawVal)
	switch schemaType {
	case "integer", "number", "boolean", "array", "object":
		var parsed any
		if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
			return parsed
		}
		return rawVal
	default:
		if trimmed == "true" || trimmed == "false" || trimmed == "null" ||
			strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") ||
			(len(trimmed) > 0 && (trimmed[0] == '-' || (trimmed[0] >= '0' && trimmed[0] <= '9'))) {
			if json.Valid([]byte(trimmed)) {
				var parsed any
				if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
					return parsed
				}
			}
		}
		return rawVal
	}
}

func parseTagToolCalls(text string, tools []json.RawMessage) ([]openAIToolCall, string, bool) {
	if !strings.Contains(text, "Call:") {
		return nil, text, false
	}

	paramTypes := toolParamTypes(tools)
	type span struct{ start, end int }
	var spans []span
	var toolCalls []openAIToolCall

	fenceLen := 0
	for i := 0; i < len(text); {
		if isLineStart(text, i) && text[i] == '`' {
			n := countBackticks(text, i)
			if n >= 3 {
				if fenceLen == 0 {
					fenceLen = n
				} else if n >= fenceLen {
					j := i + n
					for j < len(text) && (text[j] == ' ' || text[j] == '\t' || text[j] == '\r') {
						j++
					}
					if j >= len(text) || text[j] == '\n' {
						fenceLen = 0
					}
				}
				i += n
				continue
			}
		}
		if fenceLen == 0 && text[i] == '`' {
			n := countBackticks(text, i)
			endTick := strings.Index(text[i+n:], strings.Repeat("`", n))
			if endTick >= 0 && !strings.Contains(text[i+n:i+n+endTick], "\n") {
				i = i + n + endTick + n
				continue
			}
		}
		if fenceLen == 0 {
			if afterPrefix, matched := matchTagPrefix(text, i, "Call:"); matched {
				toolName, bodyStart, ok := readTagHeaderValue(text, afterPrefix)
				if ok && toolName != "" {
					bodyEnd, afterClose, closed := findTagCloseRespectingFences(text, bodyStart, "Call")
					if !closed {
						bodyEnd = len(text)
						afterClose = len(text)
					}
					callBody := text[bodyStart:bodyEnd]
					argsMap := make(map[string]any)
					toolSchema := paramTypes[toolName]

					for j := 0; j < len(callBody); {
						if afterArgPrefix, argMatched := matchTagPrefix(callBody, j, "Arg:"); argMatched {
							argName, argBodyStart, argOK := readTagHeaderValue(callBody, afterArgPrefix)
							if argOK && argName != "" {
								argBodyEnd, afterArgClose, argClosed := findTagCloseRespectingFences(callBody, argBodyStart, "Arg")
								if !argClosed {
									argBodyEnd = len(callBody)
									afterArgClose = len(callBody)
								}
								rawArgVal := stripArgFence(callBody[argBodyStart:argBodyEnd])
								argsMap[argName] = coerceArgValue(rawArgVal, toolSchema[argName])
								j = afterArgClose
								continue
							}
						}
						j++
					}

					argsJSON := "{}"
					if len(argsMap) > 0 {
						if encoded, err := json.Marshal(argsMap); err == nil {
							argsJSON = string(encoded)
						}
					}
					toolCalls = append(toolCalls, openAIToolCall{
						ID:   fmt.Sprintf("call_%s", generateShortID()),
						Type: "function",
						Function: openAIFunctionCallDesc{
							Name:      toolName,
							Arguments: argsJSON,
						},
					})
					spans = append(spans, span{start: i, end: afterClose})
					i = afterClose
					continue
				}
			}
		}
		i++
	}

	if len(toolCalls) == 0 {
		return nil, text, false
	}

	var clean strings.Builder
	prev := 0
	for _, sp := range spans {
		if sp.start > prev {
			clean.WriteString(text[prev:sp.start])
		}
		prev = sp.end
	}
	if prev < len(text) {
		clean.WriteString(text[prev:])
	}
	return toolCalls, strings.TrimSpace(clean.String()), true
}

type toolParamSchema struct {
	allowsString bool
	allowsObject bool
	allowsArray  bool
	allowsScalar bool
	hasKnownType bool
}

type declaredToolSchema struct {
	exactName            string
	properties           map[string]toolParamSchema
	additionalProperties bool
}

func parseParamSchemaType(raw json.RawMessage) toolParamSchema {
	var ps toolParamSchema
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ps
	}
	addType := func(t string) {
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "string":
			ps.allowsString = true
			ps.hasKnownType = true
		case "object":
			ps.allowsObject = true
			ps.hasKnownType = true
		case "array":
			ps.allowsArray = true
			ps.hasKnownType = true
		case "integer", "number", "boolean", "null":
			ps.allowsScalar = true
			ps.hasKnownType = true
		}
	}
	var single string
	if err := json.Unmarshal([]byte(trimmed), &single); err == nil {
		addType(single)
		return ps
	}
	var list []string
	if err := json.Unmarshal([]byte(trimmed), &list); err == nil {
		for _, item := range list {
			addType(item)
		}
	}
	return ps
}

func parseDeclaredToolSchemas(tools []json.RawMessage) (map[string]declaredToolSchema, map[string]declaredToolSchema) {
	exact := make(map[string]declaredToolSchema, len(tools))
	lower := make(map[string]declaredToolSchema, len(tools))
	for _, raw := range tools {
		var spec struct {
			Function struct {
				Name       string `json:"name"`
				Parameters struct {
					Properties map[string]struct {
						Type json.RawMessage `json:"type"`
					} `json:"properties"`
					AdditionalProperties json.RawMessage `json:"additionalProperties"`
				} `json:"parameters"`
			} `json:"function"`
		}
		if err := json.Unmarshal(raw, &spec); err != nil {
			continue
		}
		name := strings.TrimSpace(spec.Function.Name)
		if name == "" {
			continue
		}
		schema := declaredToolSchema{
			exactName:  name,
			properties: make(map[string]toolParamSchema, len(spec.Function.Parameters.Properties)),
		}
		for k, v := range spec.Function.Parameters.Properties {
			schema.properties[k] = parseParamSchemaType(v.Type)
		}
		if len(spec.Function.Parameters.AdditionalProperties) > 0 {
			var ap bool
			if err := json.Unmarshal(spec.Function.Parameters.AdditionalProperties, &ap); err == nil && ap {
				schema.additionalProperties = true
			}
		}
		exact[name] = schema
		lower[strings.ToLower(name)] = schema
	}
	return exact, lower
}

func stripAtMostOneEdgeNewline(s string) string {
	if strings.HasPrefix(s, "\r\n") {
		s = s[2:]
	} else if strings.HasPrefix(s, "\n") {
		s = s[1:]
	}
	if strings.HasSuffix(s, "\r\n") {
		s = s[:len(s)-2]
	} else if strings.HasSuffix(s, "\n") {
		s = s[:len(s)-1]
	}
	return s
}

func parseXMLOpenTagNameAttr(s string, pos int, tagName string) (nameAttr string, bodyStart int, ok bool) {
	prefix := "<" + tagName
	if !strings.HasPrefix(s[pos:], prefix) {
		return "", 0, false
	}
	i := pos + len(prefix)
	if i >= len(s) || (s[i] != ' ' && s[i] != '\t' && s[i] != '\r' && s[i] != '\n') {
		return "", 0, false
	}

	var quote byte
	tagEnd := -1
	for j := i; j < len(s); j++ {
		c := s[j]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '>' {
			tagEnd = j
			break
		}
	}
	if tagEnd < 0 {
		return "", 0, false
	}

	attrs := strings.TrimSpace(s[i:tagEnd])
	// Find name="..." or name='...'
	k := 0
	for k < len(attrs) {
		for k < len(attrs) && (attrs[k] == ' ' || attrs[k] == '\t' || attrs[k] == '\r' || attrs[k] == '\n') {
			k++
		}
		if k >= len(attrs) {
			break
		}
		keyStart := k
		for k < len(attrs) && attrs[k] != '=' && attrs[k] != ' ' && attrs[k] != '\t' && attrs[k] != '\r' && attrs[k] != '\n' {
			k++
		}
		attrKey := attrs[keyStart:k]
		for k < len(attrs) && (attrs[k] == ' ' || attrs[k] == '\t' || attrs[k] == '\r' || attrs[k] == '\n') {
			k++
		}
		if k >= len(attrs) || attrs[k] != '=' {
			return "", 0, false
		}
		k++
		for k < len(attrs) && (attrs[k] == ' ' || attrs[k] == '\t' || attrs[k] == '\r' || attrs[k] == '\n') {
			k++
		}
		if k >= len(attrs) || (attrs[k] != '"' && attrs[k] != '\'') {
			return "", 0, false
		}
		q := attrs[k]
		k++
		valStart := k
		for k < len(attrs) && attrs[k] != q {
			k++
		}
		if k >= len(attrs) {
			return "", 0, false
		}
		attrVal := attrs[valStart:k]
		k++
		if attrKey == "name" {
			nameAttr = strings.TrimSpace(attrVal)
		}
	}
	if nameAttr == "" {
		return "", 0, false
	}
	return nameAttr, tagEnd + 1, true
}

func skipXMLWhitespace(s string, pos int) int {
	for pos < len(s) && (s[pos] == ' ' || s[pos] == '\t' || s[pos] == '\r' || s[pos] == '\n') {
		pos++
	}
	return pos
}

func parseFunctionCallsXML(text string, tools []json.RawMessage) ([]openAIToolCall, string, bool) {
	const (
		openFC  = "<function_calls>"
		closeFC = "</function_calls>"
	)
	if !strings.Contains(text, openFC) {
		return nil, text, false
	}

	exactTools, lowerTools := parseDeclaredToolSchemas(tools)
	hasDeclaredTools := len(exactTools) > 0

	type span struct{ start, end int }
	var spans []span
	var toolCalls []openAIToolCall

	pos := 0
	for {
		relStart := strings.Index(text[pos:], openFC)
		if relStart < 0 {
			break
		}
		fcStart := pos + relStart
		fcBodyStart := fcStart + len(openFC)
		relEnd := strings.Index(text[fcBodyStart:], closeFC)
		if relEnd < 0 {
			return nil, text, false
		}
		fcBodyEnd := fcBodyStart + relEnd
		fcEnd := fcBodyEnd + len(closeFC)
		fcBody := text[fcBodyStart:fcBodyEnd]

		p := skipXMLWhitespace(fcBody, 0)
		blockInvokes := 0
		for p < len(fcBody) {
			invName, invBodyStart, ok := parseXMLOpenTagNameAttr(fcBody, p, "invoke")
			if !ok {
				return nil, text, false
			}
			relInvClose := strings.Index(fcBody[invBodyStart:], "</invoke>")
			if relInvClose < 0 {
				return nil, text, false
			}
			invBody := fcBody[invBodyStart : invBodyStart+relInvClose]
			p = skipXMLWhitespace(fcBody, invBodyStart+relInvClose+len("</invoke>"))

			var toolSchema declaredToolSchema
			hasMatchedTool := false
			if hasDeclaredTools {
				if matched, ok := exactTools[invName]; ok {
					toolSchema = matched
					invName = matched.exactName
					hasMatchedTool = true
				} else if matched, ok := lowerTools[strings.ToLower(invName)]; ok {
					toolSchema = matched
					invName = matched.exactName
					hasMatchedTool = true
				} else {
					return nil, text, false
				}
			}

			seenParams := make(map[string]bool)
			argsMap := make(map[string]json.RawMessage)

			q := skipXMLWhitespace(invBody, 0)
			for q < len(invBody) {
				paramName, paramBodyStart, ok := parseXMLOpenTagNameAttr(invBody, q, "parameter")
				if !ok {
					return nil, text, false
				}
				relParamClose := strings.Index(invBody[paramBodyStart:], "</parameter>")
				if relParamClose < 0 {
					return nil, text, false
				}
				rawVal := stripAtMostOneEdgeNewline(invBody[paramBodyStart : paramBodyStart+relParamClose])
				q = skipXMLWhitespace(invBody, paramBodyStart+relParamClose+len("</parameter>"))

				if seenParams[paramName] {
					return nil, text, false
				}
				seenParams[paramName] = true

				if hasMatchedTool && len(toolSchema.properties) > 0 && !toolSchema.additionalProperties {
					if _, declared := toolSchema.properties[paramName]; !declared {
						return nil, text, false
					}
				}

				propSchema, hasProp := toolSchema.properties[paramName]
				if !hasProp || !propSchema.hasKnownType || propSchema.allowsString {
					encoded, err := json.Marshal(rawVal)
					if err != nil {
						return nil, text, false
					}
					argsMap[paramName] = json.RawMessage(encoded)
				} else {
					trimmed := strings.TrimSpace(rawVal)
					if trimmed == "" || !json.Valid([]byte(trimmed)) {
						return nil, text, false
					}
					switch trimmed[0] {
					case '{':
						if !propSchema.allowsObject {
							return nil, text, false
						}
					case '[':
						if !propSchema.allowsArray {
							return nil, text, false
						}
					case '"':
						return nil, text, false
					default:
						if !propSchema.allowsScalar {
							return nil, text, false
						}
					}
					argsMap[paramName] = json.RawMessage(compactJSON(trimmed))
				}
			}

			argsJSON := "{}"
			if len(argsMap) > 0 {
				encoded, err := json.Marshal(argsMap)
				if err != nil {
					return nil, text, false
				}
				argsJSON = string(encoded)
			}

			toolCalls = append(toolCalls, openAIToolCall{
				ID:   fmt.Sprintf("call_%s", generateShortID()),
				Type: "function",
				Function: openAIFunctionCallDesc{
					Name:      invName,
					Arguments: argsJSON,
				},
			})
			blockInvokes++
		}
		if blockInvokes == 0 {
			return nil, text, false
		}
		spans = append(spans, span{start: fcStart, end: fcEnd})
		pos = fcEnd
	}

	if len(toolCalls) == 0 {
		return nil, text, false
	}

	var clean strings.Builder
	prev := 0
	for _, sp := range spans {
		if sp.start > prev {
			clean.WriteString(text[prev:sp.start])
		}
		prev = sp.end
	}
	if prev < len(text) {
		clean.WriteString(text[prev:])
	}
	return toolCalls, strings.TrimSpace(clean.String()), true
}

func parseToolCallsFromResponse(text string) ([]openAIToolCall, string, bool) {
	return parseToolCallsWithSchema(text, nil)
}

var promptTagReplacer = strings.NewReplacer(
	"<|im_start|>assistant\r\n", "",
	"<|im_start|>assistant\n", "",
	"<|im_start|>assistant", "",
	"<|im_start|>user\r\n", "",
	"<|im_start|>user\n", "",
	"<|im_start|>user", "",
	"<|im_start|>system\r\n", "",
	"<|im_start|>system\n", "",
	"<|im_start|>system", "",
	"<|im_start|>tool\r\n", "",
	"<|im_start|>tool\n", "",
	"<|im_start|>tool", "",
	"<|im_start|>", "",
	"<|im_end|>", "",
)

func stripPromptTagHallucinations(text string) string {
	if !strings.Contains(text, "<|im_") {
		return text
	}
	for {
		idx := strings.Index(text, "<|im_start|>tool")
		if idx < 0 {
			break
		}
		prefix := text[:idx]
		rest := text[idx+len("<|im_start|>tool"):]
		if asstIdx := strings.Index(rest, "<|im_start|>assistant"); asstIdx >= 0 {
			suffix := rest[asstIdx+len("<|im_start|>assistant"):]
			suffix = strings.TrimPrefix(suffix, "\r\n")
			suffix = strings.TrimPrefix(suffix, "\n")
			cleanPrefix := strings.TrimRight(promptTagReplacer.Replace(prefix), " \t\r\n")
			if cleanPrefix != "" && strings.TrimSpace(suffix) != "" {
				text = cleanPrefix + "\n" + suffix
			} else {
				text = cleanPrefix + suffix
			}
		} else {
			text = prefix
			break
		}
	}
	text = promptTagReplacer.Replace(text)
	return strings.TrimSpace(text)
}

func diagnoseToolCallFailure(text string, tools []json.RawMessage) string {
	hasFC := strings.Contains(text, "<function_calls")
	hasInvoke := strings.Contains(text, "<invoke")
	if !hasFC && !hasInvoke {
		return ""
	}

	const (
		openFC    = "<function_calls>"
		closeFC   = "</" + "function_calls>"
		closeInv  = "</" + "invoke>"
		closeParm = "</" + "parameter>"
	)
	if !strings.Contains(text, openFC) {
		if hasFC {
			return "Malformed <function_calls> opening tag; use exact " + openFC + "..." + closeFC + "."
		}
		return "Found <invoke> outside " + openFC + "..." + closeFC + " wrapper."
	}

	exactTools, lowerTools := parseDeclaredToolSchemas(tools)
	hasDeclaredTools := len(exactTools) > 0
	allowedNames := strings.Join(toolNamesFromSpecs(tools), ", ")

	pos := 0
	for {
		relStart := strings.Index(text[pos:], openFC)
		if relStart < 0 {
			break
		}
		fcStart := pos + relStart
		fcBodyStart := fcStart + len(openFC)
		relEnd := strings.Index(text[fcBodyStart:], closeFC)
		if relEnd < 0 {
			return "Unclosed <function_calls> block (missing " + closeFC + ")."
		}
		fcBodyEnd := fcBodyStart + relEnd
		fcEnd := fcBodyEnd + len(closeFC)
		fcBody := text[fcBodyStart:fcBodyEnd]

		p := skipXMLWhitespace(fcBody, 0)
		blockInvokes := 0
		for p < len(fcBody) {
			invName, invBodyStart, ok := parseXMLOpenTagNameAttr(fcBody, p, "invoke")
			if !ok {
				return "Malformed <invoke> tag; use exact <invoke name=\"tool_name\">..." + closeInv + "."
			}
			relInvClose := strings.Index(fcBody[invBodyStart:], closeInv)
			if relInvClose < 0 {
				return fmt.Sprintf("Unclosed <invoke name=%q> tag (missing %s).", invName, closeInv)
			}
			invBody := fcBody[invBodyStart : invBodyStart+relInvClose]
			p = skipXMLWhitespace(fcBody, invBodyStart+relInvClose+len(closeInv))

			var toolSchema declaredToolSchema
			hasMatchedTool := false
			if hasDeclaredTools {
				if matched, ok := exactTools[invName]; ok {
					toolSchema = matched
					invName = matched.exactName
					hasMatchedTool = true
				} else if matched, ok := lowerTools[strings.ToLower(invName)]; ok {
					toolSchema = matched
					invName = matched.exactName
					hasMatchedTool = true
				} else {
					if allowedNames != "" {
						return fmt.Sprintf("Unknown tool %q; allowed tools: %s.", invName, allowedNames)
					}
					return fmt.Sprintf("Unknown tool %q.", invName)
				}
			}

			seenParams := make(map[string]bool)
			q := skipXMLWhitespace(invBody, 0)
			for q < len(invBody) {
				paramName, paramBodyStart, ok := parseXMLOpenTagNameAttr(invBody, q, "parameter")
				if !ok {
					snippet := invBody[q:]
					if gt := strings.IndexByte(snippet, '>'); gt >= 0 && gt < 40 {
						snippet = snippet[:gt+1]
					} else if len(snippet) > 32 {
						snippet = snippet[:32]
					}
					return fmt.Sprintf("Malformed parameter tag %q inside tool %q; use exact <parameter name=\"...\">...%s.", strings.TrimSpace(snippet), invName, closeParm)
				}
				relParamClose := strings.Index(invBody[paramBodyStart:], closeParm)
				if relParamClose < 0 {
					return fmt.Sprintf("Unclosed <parameter name=%q> tag inside tool %q (missing %s).", paramName, invName, closeParm)
				}
				rawVal := stripAtMostOneEdgeNewline(invBody[paramBodyStart : paramBodyStart+relParamClose])
				q = skipXMLWhitespace(invBody, paramBodyStart+relParamClose+len(closeParm))

				if seenParams[paramName] {
					return fmt.Sprintf("Duplicate parameter %q in tool %q.", paramName, invName)
				}
				seenParams[paramName] = true

				if hasMatchedTool && len(toolSchema.properties) > 0 && !toolSchema.additionalProperties {
					if _, declared := toolSchema.properties[paramName]; !declared {
						return fmt.Sprintf("Unknown parameter %q for tool %q.", paramName, invName)
					}
				}

				propSchema, hasProp := toolSchema.properties[paramName]
				if hasProp && propSchema.hasKnownType && !propSchema.allowsString {
					trimmed := strings.TrimSpace(rawVal)
					if trimmed == "" || !json.Valid([]byte(trimmed)) {
						return fmt.Sprintf("Invalid JSON value for non-string parameter %q in tool %q.", paramName, invName)
					}
					switch trimmed[0] {
					case '{':
						if !propSchema.allowsObject {
							return fmt.Sprintf("Invalid object value for parameter %q in tool %q.", paramName, invName)
						}
					case '[':
						if !propSchema.allowsArray {
							return fmt.Sprintf("Invalid array value for parameter %q in tool %q.", paramName, invName)
						}
					case '"':
						return fmt.Sprintf("Invalid string value for non-string parameter %q in tool %q.", paramName, invName)
					default:
						if !propSchema.allowsScalar {
							return fmt.Sprintf("Invalid scalar value for parameter %q in tool %q.", paramName, invName)
						}
					}
				}
			}
			blockInvokes++
		}
		if blockInvokes == 0 {
			return "Empty <function_calls> block with no <invoke> elements."
		}
		pos = fcEnd
	}
	return ""
}

func buildToolCallRetryPrompt(failureReason string, tools []json.RawMessage) string {
	var b strings.Builder
	b.WriteString("Your previous tool call was malformed and could not be parsed: ")
	b.WriteString(strings.TrimSpace(failureReason))
	b.WriteString("\n")
	if names := toolNamesFromSpecs(tools); len(names) > 0 {
		b.WriteString("Declared tools (exact case-sensitive names): ")
		b.WriteString(strings.Join(names, ", "))
		b.WriteString(".\n")
	}
	b.WriteString("Re-emit ONLY the corrected <function_calls> block using exact <invoke name=\"tool_name\"><parameter name=\"param_name\">value" + "</" + "parameter>" + "</" + "invoke> syntax and ONLY declared tools. If no tool call is needed, reply with plain text and no <function_calls> block.")
	return b.String()
}

func parseToolCallsWithSchema(text string, tools []json.RawMessage) ([]openAIToolCall, string, bool) {
	if strings.Contains(text, "<function_calls>") {
		calls, clean, ok := parseFunctionCallsXML(text, tools)
		return calls, stripPromptTagHallucinations(clean), ok
	}
	if calls, clean, ok := parseTagToolCalls(text, tools); ok {
		return calls, stripPromptTagHallucinations(clean), true
	}
	payloads := fencedToolCallPayloads(text)
	for _, payload := range payloads {
		candidates, ok := tryUnmarshalToolCalls(payload)
		if !ok {
			continue
		}
		var toolCalls []openAIToolCall
		for _, c := range candidates {
			toolCalls = append(toolCalls, openAIToolCall{
				ID:   fmt.Sprintf("call_%s", generateShortID()),
				Type: "function",
				Function: openAIFunctionCallDesc{
					Name:      c.Name,
					Arguments: normalizeArguments(c.Arguments),
				},
			})
		}
		cleanText := stripPromptTagHallucinations(stripToolCallFences(text))
		return toolCalls, cleanText, true
	}
	return nil, stripPromptTagHallucinations(text), false
}

func stripToolCallFences(text string) string {
	for _, payload := range fencedToolCallPayloads(text) {
		start := strings.Index(text, payload)
		if start < 0 {
			continue
		}
		fenceStart := strings.LastIndex(text[:start], "```")
		if fenceStart < 0 {
			continue
		}
		fenceEnd := findClosingFence(text, start+len(payload))
		if fenceEnd < 0 {
			// Unclosed fence at EOF: strip from opening fence to end
			return strings.TrimSpace(text[:fenceStart])
		}
		afterFence := fenceEnd + 3
		if strings.HasPrefix(text[fenceEnd:], "\n```") {
			afterFence = fenceEnd + 4
		}
		return strings.TrimSpace(text[:fenceStart] + text[afterFence:])
	}
	return text
}

func buildOpenAIResponse(modelID, content, reasoningContent, conversationID string, toolCalls []openAIToolCall, usage map[string]int, finishReason string) ([]byte, error) {
	choice := map[string]any{
		"index": 0,
		"message": map[string]any{
			"role":    "assistant",
			"content": content,
		},
		"finish_reason": finishReason,
	}
	if reasoningContent != "" {
		choice["message"].(map[string]any)["reasoning_content"] = reasoningContent
	}
	if len(toolCalls) > 0 {
		outCalls := make([]openAIToolCall, len(toolCalls))
		for i, tc := range toolCalls {
			tc.Index = nil
			outCalls[i] = tc
		}
		choice["message"].(map[string]any)["tool_calls"] = outCalls
		choice["finish_reason"] = "tool_calls"
	}

	response := map[string]any{
		"id":      fmt.Sprintf("chatcmpl-%s", generateShortID()),
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   modelID,
		"choices": []any{choice},
	}
	if usage != nil {
		response["usage"] = usage
	} else {
		response["usage"] = estimateUsage(content)
	}
	if conversationID != "" {
		response["conversation_id"] = conversationID
	}
	return json.Marshal(response)
}

func buildOpenAIStreamChunk(id, modelID, contentDelta, reasoningDelta, conversationID string, toolCalls []openAIToolCall, finishReason string, isFirst bool, created int64) ([]byte, error) {
	delta := map[string]any{}
	if isFirst && finishReason == "" {
		delta["role"] = "assistant"
	}
	if contentDelta != "" {
		delta["content"] = contentDelta
	}
	if reasoningDelta != "" {
		delta["reasoning_content"] = reasoningDelta
	}
	if len(toolCalls) > 0 {
		outCalls := make([]openAIToolCall, len(toolCalls))
		for i, tc := range toolCalls {
			if tc.Index == nil {
				tc.Index = intPtr(i)
			} else {
				tc.Index = intPtr(*tc.Index)
			}
			outCalls[i] = tc
		}
		delta["tool_calls"] = outCalls
	}

	choice := map[string]any{
		"index": 0,
		"delta": delta,
	}
	if finishReason != "" {
		choice["finish_reason"] = finishReason
	}

	chunk := map[string]any{
		"id":      id,
		"object":  "chat.completion.chunk",
		"created": created,
		"model":   modelID,
		"choices": []any{choice},
	}
	if (isFirst || finishReason != "") && conversationID != "" {
		chunk["conversation_id"] = conversationID
	}
	return json.Marshal(chunk)
}

func estimateUsage(text string) map[string]int {
	runes := []rune(text)
	cjk, other := 0, 0
	for _, r := range runes {
		if isCJKRune(r) {
			cjk++
		} else {
			other++
		}
	}
	total := cjk + (other+3)/4
	return map[string]int{
		"prompt_tokens":     0,
		"completion_tokens": total,
		"total_tokens":      total,
	}
}

func isCJKRune(r rune) bool {
	if r < 0x1100 {
		return false
	}
	return r >= 0x4E00 && r <= 0x9FFF || // Han
		r >= 0x3040 && r <= 0x309F || // Hiragana
		r >= 0x30A0 && r <= 0x30FF || // Katakana
		r >= 0xAC00 && r <= 0xD7AF // Hangul
}

func estimateTokens(text string) int {
	if text == "" {
		return 0
	}
	cjkCount := 0
	otherCount := 0
	for _, r := range text {
		if isCJKRune(r) {
			cjkCount++
		} else {
			otherCount++
		}
	}
	// CJK runes ~1 token each, other chars ~4 per token
	return cjkCount + (otherCount+3)/4
}
