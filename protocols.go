package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

const (
	protocolChatCompletions = "chat-completions"
	protocolResponses       = "responses"
	protocolAnthropic       = "anthropic"
	protocolGemini          = "gemini"
)

func normalizeProtocol(format, sourceFormat string) string {
	for _, candidate := range []string{format, sourceFormat} {
		switch strings.ToLower(strings.TrimSpace(candidate)) {
		case "anthropic", "claude":
			return protocolAnthropic
		case "responses", "openai-responses", "openai-response", "response", "codex":
			return protocolResponses
		case "gemini", "google", "gemini-native":
			return protocolGemini
		case "chat-completions", "openai":
			return protocolChatCompletions
		}
	}
	return protocolChatCompletions
}

func detectProtocol(format, sourceFormat string, payload []byte) string {
	proto := normalizeProtocol(format, sourceFormat)
	if proto == protocolChatCompletions {
		formatLower := strings.ToLower(strings.TrimSpace(format))
		sourceLower := strings.ToLower(strings.TrimSpace(sourceFormat))
		explicitChat := formatLower == "chat-completions" || formatLower == "openai" || sourceLower == "chat-completions" || sourceLower == "openai"
		if !explicitChat {
			var m map[string]json.RawMessage
			if err := json.Unmarshal(payload, &m); err == nil {
				if _, hasInput := m["input"]; hasInput && len(m["input"]) > 0 && string(m["input"]) != "null" {
					if _, hasMessages := m["messages"]; !hasMessages {
						return protocolResponses
					}
				}
			}
		}
	}
	return proto
}

func decodeExecutorRequest(protocol string, payload []byte, reqModel, defaultModel string) (chatCompletionRequest, error) {
	switch protocol {
	case protocolAnthropic:
		return decodeAnthropicRequest(payload, defaultModel)
	case protocolResponses:
		return decodeResponsesRequest(payload, defaultModel)
	case protocolGemini:
		return decodeGeminiNativeRequest(payload, nonEmpty(reqModel, defaultModel))
	default:
		req, err := decodeChatRequest(payload)
		if err != nil {
			return req, err
		}
		if req.Model == "" {
			req.Model = nonEmpty(reqModel, defaultModel)
		}
		return req, nil
	}
}

func mustRawJSON(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}

func extractTextFromRawOrBlocks(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &blocks); err == nil {
		var parts []string
		for _, b := range blocks {
			if b.Text != "" {
				parts = append(parts, b.Text)
			}
		}
		return strings.Join(parts, "\n")
	}
	return trimmed
}

func decodeAnthropicRequest(raw []byte, defaultModel string) (chatCompletionRequest, error) {
	if len(raw) == 0 {
		return chatCompletionRequest{}, pError(errorCodeRequestScoped, "anthropic payload is empty", http.StatusBadRequest)
	}
	var req struct {
		Model    string          `json:"model"`
		System   json.RawMessage `json:"system,omitempty"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
		Tools []struct {
			Name        string          `json:"name"`
			Description string          `json:"description,omitempty"`
			InputSchema json.RawMessage `json:"input_schema,omitempty"`
		} `json:"tools,omitempty"`
		ToolChoice    map[string]any `json:"tool_choice,omitempty"`
		StopSequences []string       `json:"stop_sequences,omitempty"`
		Thinking      *struct {
			Type         string `json:"type"`
			BudgetTokens int    `json:"budget_tokens"`
		} `json:"thinking,omitempty"`
		Stream bool `json:"stream"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return chatCompletionRequest{}, pError(errorCodeRequestScoped, "invalid anthropic JSON: "+err.Error(), http.StatusBadRequest)
	}

	out := chatCompletionRequest{
		Model:  nonEmpty(req.Model, defaultModel),
		Stream: req.Stream,
	}

	if sysText := strings.TrimSpace(extractTextFromRawOrBlocks(req.System)); sysText != "" {
		out.Messages = append(out.Messages, chatMessage{
			Role:    "system",
			Content: mustRawJSON(sysText),
		})
	}

	for msgIdx, m := range req.Messages {
		role := strings.ToLower(strings.TrimSpace(m.Role))
		if role == "" {
			role = "user"
		}
		var strContent string
		if err := json.Unmarshal(m.Content, &strContent); err == nil {
			out.Messages = append(out.Messages, chatMessage{
				Role:    role,
				Content: mustRawJSON(strContent),
			})
			continue
		}

		var blocks []struct {
			Type      string          `json:"type"`
			Text      string          `json:"text,omitempty"`
			ID        string          `json:"id,omitempty"`
			Name      string          `json:"name,omitempty"`
			Input     json.RawMessage `json:"input,omitempty"`
			ToolUseID string          `json:"tool_use_id,omitempty"`
			Content   json.RawMessage `json:"content,omitempty"`
			Source    *struct {
				Type      string `json:"type"`
				MediaType string `json:"media_type"`
				Data      string `json:"data"`
			} `json:"source,omitempty"`
		}
		if err := json.Unmarshal(m.Content, &blocks); err != nil {
			out.Messages = append(out.Messages, chatMessage{
				Role:    role,
				Content: m.Content,
			})
			continue
		}

		var contentParts []map[string]any
		var toolCalls []openAIToolCall
		var toolResults []chatMessage

		for _, b := range blocks {
			switch b.Type {
			case "text":
				if b.Text != "" {
					contentParts = append(contentParts, map[string]any{"type": "text", "text": b.Text})
				}
			case "image":
				if b.Source != nil && b.Source.Type == "base64" && b.Source.Data != "" {
					mt := nonEmpty(b.Source.MediaType, "image/png")
					dataURL := fmt.Sprintf("data:%s;base64,%s", mt, b.Source.Data)
					contentParts = append(contentParts, map[string]any{
						"type":      "image_url",
						"image_url": map[string]string{"url": dataURL},
					})
				}
			case "tool_use":
				toolCalls = append(toolCalls, openAIToolCall{
					Index: intPtr(len(toolCalls)),
					ID:    nonEmpty(b.ID, fmt.Sprintf("call_req_%d_%d", msgIdx, len(toolCalls))),
					Type:  "function",
					Function: openAIFunctionCallDesc{
						Name:      b.Name,
						Arguments: normalizeArguments(b.Input),
					},
				})
			case "tool_result":
				toolResults = append(toolResults, chatMessage{
					Role:       "tool",
					ToolCallID: b.ToolUseID,
					Content:    mustRawJSON(extractTextFromRawOrBlocks(b.Content)),
				})
			}
		}

		if len(contentParts) > 0 || len(toolCalls) > 0 {
			msg := chatMessage{Role: role}
			if len(contentParts) == 1 && contentParts[0]["type"] == "text" {
				msg.Content = mustRawJSON(contentParts[0]["text"])
			} else if len(contentParts) > 0 {
				msg.Content = mustRawJSON(contentParts)
			}
			if len(toolCalls) > 0 {
				msg.ToolCalls = mustRawJSON(toolCalls)
			}
			out.Messages = append(out.Messages, msg)
		}
		out.Messages = append(out.Messages, toolResults...)
	}

	if len(out.Messages) == 0 {
		return chatCompletionRequest{}, pError(errorCodeRequestScoped, "messages must contain at least one message", http.StatusBadRequest)
	}

	for _, t := range req.Tools {
		if strings.TrimSpace(t.Name) == "" {
			continue
		}
		fn := map[string]any{
			"name":        t.Name,
			"description": t.Description,
		}
		if len(t.InputSchema) > 0 && string(t.InputSchema) != "null" {
			fn["parameters"] = t.InputSchema
		}
		out.Tools = append(out.Tools, mustRawJSON(map[string]any{
			"type":     "function",
			"function": fn,
		}))
	}

	if req.ToolChoice != nil {
		tcType, _ := req.ToolChoice["type"].(string)
		switch strings.ToLower(strings.TrimSpace(tcType)) {
		case "none":
			out.ToolChoice = "none"
		case "any":
			out.ToolChoice = "required"
		case "tool":
			if name, _ := req.ToolChoice["name"].(string); name != "" {
				out.ToolChoice = map[string]any{
					"type":     "function",
					"function": map[string]any{"name": name},
				}
			}
		default:
			out.ToolChoice = "auto"
		}
	}

	if len(req.StopSequences) > 0 {
		out.Stop = mustRawJSON(req.StopSequences)
	}

	if req.Thinking != nil && strings.EqualFold(req.Thinking.Type, "enabled") {
		switch {
		case req.Thinking.BudgetTokens >= 16000:
			out.ReasoningEffort = "high"
		case req.Thinking.BudgetTokens >= 4000:
			out.ReasoningEffort = "medium"
		default:
			out.ReasoningEffort = "low"
		}
	}

	return out, nil
}

func decodeResponsesRequest(raw []byte, defaultModel string) (chatCompletionRequest, error) {
	if len(raw) == 0 {
		return chatCompletionRequest{}, pError(errorCodeRequestScoped, "responses payload is empty", http.StatusBadRequest)
	}
	var req struct {
		Model        string            `json:"model"`
		Instructions string            `json:"instructions,omitempty"`
		Input        json.RawMessage   `json:"input"`
		Tools        []json.RawMessage `json:"tools,omitempty"`
		ToolChoice   any               `json:"tool_choice,omitempty"`
		Reasoning    *struct {
			Effort string `json:"effort"`
		} `json:"reasoning,omitempty"`
		Stream bool `json:"stream"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return chatCompletionRequest{}, pError(errorCodeRequestScoped, "invalid responses JSON: "+err.Error(), http.StatusBadRequest)
	}

	out := chatCompletionRequest{
		Model:      nonEmpty(req.Model, defaultModel),
		ToolChoice: req.ToolChoice,
		Stream:     req.Stream,
	}
	if req.Reasoning != nil {
		out.ReasoningEffort = normalizeEffort(req.Reasoning.Effort)
	}
	if strings.TrimSpace(req.Instructions) != "" {
		out.Messages = append(out.Messages, chatMessage{
			Role:    "system",
			Content: mustRawJSON(req.Instructions),
		})
	}

	var inputStr string
	if err := json.Unmarshal(req.Input, &inputStr); err == nil {
		if strings.TrimSpace(inputStr) != "" {
			out.Messages = append(out.Messages, chatMessage{
				Role:    "user",
				Content: mustRawJSON(inputStr),
			})
		}
	} else {
		var items []struct {
			Type      string          `json:"type"`
			Role      string          `json:"role,omitempty"`
			Content   json.RawMessage `json:"content,omitempty"`
			CallID    string          `json:"call_id,omitempty"`
			Name      string          `json:"name,omitempty"`
			Arguments string          `json:"arguments,omitempty"`
			Output    json.RawMessage `json:"output,omitempty"`
		}
		if err := json.Unmarshal(req.Input, &items); err != nil {
			return chatCompletionRequest{}, pError(errorCodeRequestScoped, "invalid responses input: "+err.Error(), http.StatusBadRequest)
		}
		for msgIdx, item := range items {
			switch item.Type {
			case "function_call":
				tc := []openAIToolCall{{
					Index: intPtr(0),
					ID:    nonEmpty(item.CallID, fmt.Sprintf("call_req_%d_0", msgIdx)),
					Type:  "function",
					Function: openAIFunctionCallDesc{
						Name:      item.Name,
						Arguments: item.Arguments,
					},
				}}
				out.Messages = append(out.Messages, chatMessage{
					Role:      "assistant",
					ToolCalls: mustRawJSON(tc),
				})
			case "function_call_output":
				out.Messages = append(out.Messages, chatMessage{
					Role:       "tool",
					ToolCallID: item.CallID,
					Content:    mustRawJSON(extractTextFromRawOrBlocks(item.Output)),
				})
			default:
				role := strings.ToLower(strings.TrimSpace(item.Role))
				if role == "" {
					role = "user"
				}
				var s string
				if err := json.Unmarshal(item.Content, &s); err == nil {
					out.Messages = append(out.Messages, chatMessage{
						Role:    role,
						Content: mustRawJSON(s),
					})
					continue
				}
				var parts []map[string]any
				if err := json.Unmarshal(item.Content, &parts); err == nil {
					var normParts []map[string]any
					for _, p := range parts {
						ptype, _ := p["type"].(string)
						switch ptype {
						case "input_text", "output_text", "text":
							if t, _ := p["text"].(string); t != "" {
								normParts = append(normParts, map[string]any{"type": "text", "text": t})
							}
						case "input_image", "image_url":
							if u, _ := p["image_url"].(string); u != "" {
								normParts = append(normParts, map[string]any{"type": "image_url", "image_url": map[string]string{"url": u}})
							} else if m, ok := p["image_url"].(map[string]any); ok {
								normParts = append(normParts, map[string]any{"type": "image_url", "image_url": m})
							}
						}
					}
					if len(normParts) == 1 && normParts[0]["type"] == "text" {
						out.Messages = append(out.Messages, chatMessage{Role: role, Content: mustRawJSON(normParts[0]["text"])})
					} else if len(normParts) > 0 {
						out.Messages = append(out.Messages, chatMessage{Role: role, Content: mustRawJSON(normParts)})
					}
				}
			}
		}
	}

	if len(out.Messages) == 0 {
		return chatCompletionRequest{}, pError(errorCodeRequestScoped, "responses input must contain at least one item", http.StatusBadRequest)
	}

	for _, rawTool := range req.Tools {
		var t struct {
			Type        string          `json:"type"`
			Name        string          `json:"name,omitempty"`
			Description string          `json:"description,omitempty"`
			Parameters  json.RawMessage `json:"parameters,omitempty"`
			Function    json.RawMessage `json:"function,omitempty"`
		}
		if err := json.Unmarshal(rawTool, &t); err != nil {
			continue
		}
		if len(t.Function) > 0 && string(t.Function) != "null" {
			out.Tools = append(out.Tools, rawTool)
		} else if t.Name != "" {
			fn := map[string]any{
				"name":        t.Name,
				"description": t.Description,
			}
			if len(t.Parameters) > 0 && string(t.Parameters) != "null" {
				fn["parameters"] = t.Parameters
			}
			out.Tools = append(out.Tools, mustRawJSON(map[string]any{
				"type":     "function",
				"function": fn,
			}))
		}
	}

	return out, nil
}

func decodeGeminiNativeRequest(raw []byte, reqModel string) (chatCompletionRequest, error) {
	if len(raw) == 0 {
		return chatCompletionRequest{}, pError(errorCodeRequestScoped, "gemini payload is empty", http.StatusBadRequest)
	}
	type geminiPart struct {
		Text       string `json:"text,omitempty"`
		InlineData *struct {
			MimeType string `json:"mimeType"`
			Data     string `json:"data"`
		} `json:"inlineData,omitempty"`
		FunctionCall *struct {
			Name string          `json:"name"`
			Args json.RawMessage `json:"args,omitempty"`
		} `json:"functionCall,omitempty"`
		FunctionResponse *struct {
			Name     string          `json:"name"`
			Response json.RawMessage `json:"response,omitempty"`
		} `json:"functionResponse,omitempty"`
	}
	var req struct {
		SystemInstruction *struct {
			Parts []geminiPart `json:"parts"`
		} `json:"systemInstruction,omitempty"`
		Contents []struct {
			Role  string       `json:"role"`
			Parts []geminiPart `json:"parts"`
		} `json:"contents"`
		Tools []struct {
			FunctionDeclarations []struct {
				Name        string          `json:"name"`
				Description string          `json:"description,omitempty"`
				Parameters  json.RawMessage `json:"parameters,omitempty"`
			} `json:"functionDeclarations,omitempty"`
		} `json:"tools,omitempty"`
		GenerationConfig *struct {
			StopSequences    []string `json:"stopSequences,omitempty"`
			ResponseMimeType string   `json:"responseMimeType,omitempty"`
			ThinkingConfig   *struct {
				ThinkingBudget int    `json:"thinkingBudget,omitempty"`
				ThinkingLevel  string `json:"thinkingLevel,omitempty"`
			} `json:"thinkingConfig,omitempty"`
		} `json:"generationConfig,omitempty"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return chatCompletionRequest{}, pError(errorCodeRequestScoped, "invalid gemini JSON: "+err.Error(), http.StatusBadRequest)
	}

	out := chatCompletionRequest{Model: reqModel}

	if req.SystemInstruction != nil {
		var sysParts []string
		for _, p := range req.SystemInstruction.Parts {
			if p.Text != "" {
				sysParts = append(sysParts, p.Text)
			}
		}
		if len(sysParts) > 0 {
			out.Messages = append(out.Messages, chatMessage{
				Role:    "system",
				Content: mustRawJSON(strings.Join(sysParts, "\n")),
			})
		}
	}

	for contentIdx, c := range req.Contents {
		role := strings.ToLower(strings.TrimSpace(c.Role))
		if role == "model" {
			role = "assistant"
		} else if role == "" {
			role = "user"
		}
		var contentParts []map[string]any
		var toolCalls []openAIToolCall
		var toolResults []chatMessage

		for _, p := range c.Parts {
			if p.Text != "" {
				contentParts = append(contentParts, map[string]any{"type": "text", "text": p.Text})
			}
			if p.InlineData != nil && p.InlineData.Data != "" {
				mt := nonEmpty(p.InlineData.MimeType, "image/png")
				dataURL := fmt.Sprintf("data:%s;base64,%s", mt, p.InlineData.Data)
				contentParts = append(contentParts, map[string]any{
					"type":      "image_url",
					"image_url": map[string]string{"url": dataURL},
				})
			}
			if p.FunctionCall != nil && p.FunctionCall.Name != "" {
				toolCalls = append(toolCalls, openAIToolCall{
					Index: intPtr(len(toolCalls)),
					ID:    fmt.Sprintf("call_gn_%d_%d", contentIdx, len(toolCalls)),
					Type:  "function",
					Function: openAIFunctionCallDesc{
						Name:      p.FunctionCall.Name,
						Arguments: normalizeArguments(p.FunctionCall.Args),
					},
				})
			}
			if p.FunctionResponse != nil && p.FunctionResponse.Name != "" {
				outStr := strings.TrimSpace(string(p.FunctionResponse.Response))
				if outStr == "" {
					outStr = "{}"
				}
				toolResults = append(toolResults, chatMessage{
					Role:    "tool",
					Name:    p.FunctionResponse.Name,
					Content: mustRawJSON(outStr),
				})
			}
		}

		if len(contentParts) > 0 || len(toolCalls) > 0 {
			msg := chatMessage{Role: role}
			if len(contentParts) == 1 && contentParts[0]["type"] == "text" {
				msg.Content = mustRawJSON(contentParts[0]["text"])
			} else if len(contentParts) > 0 {
				msg.Content = mustRawJSON(contentParts)
			}
			if len(toolCalls) > 0 {
				msg.ToolCalls = mustRawJSON(toolCalls)
			}
			out.Messages = append(out.Messages, msg)
		}
		out.Messages = append(out.Messages, toolResults...)
	}

	if len(out.Messages) == 0 {
		return chatCompletionRequest{}, pError(errorCodeRequestScoped, "gemini contents must contain at least one item", http.StatusBadRequest)
	}

	for _, tg := range req.Tools {
		for _, decl := range tg.FunctionDeclarations {
			if strings.TrimSpace(decl.Name) == "" {
				continue
			}
			fn := map[string]any{
				"name":        decl.Name,
				"description": decl.Description,
			}
			if len(decl.Parameters) > 0 && string(decl.Parameters) != "null" {
				fn["parameters"] = decl.Parameters
			}
			out.Tools = append(out.Tools, mustRawJSON(map[string]any{
				"type":     "function",
				"function": fn,
			}))
		}
	}

	if req.GenerationConfig != nil {
		if len(req.GenerationConfig.StopSequences) > 0 {
			out.Stop = mustRawJSON(req.GenerationConfig.StopSequences)
		}
		if strings.EqualFold(strings.TrimSpace(req.GenerationConfig.ResponseMimeType), "application/json") {
			out.ResponseFormat = json.RawMessage(`{"type":"json_object"}`)
		}
		if tc := req.GenerationConfig.ThinkingConfig; tc != nil {
			if lvl := normalizeEffort(tc.ThinkingLevel); lvl != "" {
				out.ReasoningEffort = lvl
			} else if tc.ThinkingBudget >= 16000 {
				out.ReasoningEffort = "high"
			} else if tc.ThinkingBudget >= 4000 {
				out.ReasoningEffort = "medium"
			} else if tc.ThinkingBudget > 0 {
				out.ReasoningEffort = "low"
			}
		}
	}

	return out, nil
}

func usageCounts(usage map[string]int) (inTok, outTok, totalTok int) {
	if usage != nil {
		inTok = usage["prompt_tokens"]
		outTok = usage["completion_tokens"]
		totalTok = usage["total_tokens"]
	}
	if totalTok == 0 {
		totalTok = inTok + outTok
	}
	return inTok, outTok, totalTok
}

func buildAnthropicResponse(modelID, content, reasoning string, toolCalls []openAIToolCall, usage map[string]int) ([]byte, error) {
	var blocks []map[string]any
	if strings.TrimSpace(reasoning) != "" {
		blocks = append(blocks, map[string]any{
			"type":     "thinking",
			"thinking": reasoning,
		})
	}
	if strings.TrimSpace(content) != "" {
		blocks = append(blocks, map[string]any{
			"type": "text",
			"text": content,
		})
	}
	for _, tc := range toolCalls {
		var inputObj any = map[string]any{}
		if tc.Function.Arguments != "" {
			_ = json.Unmarshal([]byte(tc.Function.Arguments), &inputObj)
		}
		blocks = append(blocks, map[string]any{
			"type":  "tool_use",
			"id":    tc.ID,
			"name":  tc.Function.Name,
			"input": inputObj,
		})
	}
	if len(blocks) == 0 {
		blocks = append(blocks, map[string]any{"type": "text", "text": ""})
	}

	stopReason := "end_turn"
	if len(toolCalls) > 0 {
		stopReason = "tool_use"
	}
	inTok, outTok, _ := usageCounts(usage)

	return json.Marshal(map[string]any{
		"id":          "msg_" + generateShortID(),
		"type":        "message",
		"role":        "assistant",
		"model":       modelID,
		"content":     blocks,
		"stop_reason": stopReason,
		"usage": map[string]int{
			"input_tokens":  inTok,
			"output_tokens": outTok,
		},
	})
}

func buildResponsesResponse(modelID, content, reasoning string, toolCalls []openAIToolCall, usage map[string]int) ([]byte, error) {
	var output []map[string]any
	if strings.TrimSpace(reasoning) != "" {
		output = append(output, map[string]any{
			"id":      "rs_" + generateShortID(),
			"type":    "reasoning",
			"summary": []map[string]any{{"type": "summary_text", "text": reasoning}},
		})
	}
	if strings.TrimSpace(content) != "" || len(toolCalls) == 0 {
		output = append(output, map[string]any{
			"id":     "msg_" + generateShortID(),
			"type":   "message",
			"status": "completed",
			"role":   "assistant",
			"content": []map[string]any{
				{"type": "output_text", "text": content},
			},
		})
	}
	for _, tc := range toolCalls {
		output = append(output, map[string]any{
			"id":        "fc_" + generateShortID(),
			"type":      "function_call",
			"status":    "completed",
			"call_id":   tc.ID,
			"name":      tc.Function.Name,
			"arguments": tc.Function.Arguments,
		})
	}

	inTok, outTok, totalTok := usageCounts(usage)
	return json.Marshal(map[string]any{
		"id":     "resp_" + generateShortID(),
		"object": "response",
		"status": "completed",
		"model":  modelID,
		"output": output,
		"usage": map[string]int{
			"input_tokens":  inTok,
			"output_tokens": outTok,
			"total_tokens":  totalTok,
		},
	})
}

func buildGeminiNativeResponse(content, reasoning string, toolCalls []openAIToolCall, usage map[string]int) ([]byte, error) {
	var parts []map[string]any
	if strings.TrimSpace(reasoning) != "" {
		parts = append(parts, map[string]any{
			"text":    reasoning,
			"thought": true,
		})
	}
	if strings.TrimSpace(content) != "" {
		parts = append(parts, map[string]any{"text": content})
	}
	for _, tc := range toolCalls {
		var argsObj any = map[string]any{}
		if tc.Function.Arguments != "" {
			_ = json.Unmarshal([]byte(tc.Function.Arguments), &argsObj)
		}
		parts = append(parts, map[string]any{
			"functionCall": map[string]any{
				"name": tc.Function.Name,
				"args": argsObj,
			},
		})
	}
	if len(parts) == 0 {
		parts = append(parts, map[string]any{"text": ""})
	}

	inTok, outTok, totalTok := usageCounts(usage)
	return json.Marshal(map[string]any{
		"candidates": []map[string]any{
			{
				"index": 0,
				"content": map[string]any{
					"role":  "model",
					"parts": parts,
				},
				"finishReason": "STOP",
			},
		},
		"usageMetadata": map[string]int{
			"promptTokenCount":     inTok,
			"candidatesTokenCount": outTok,
			"totalTokenCount":      totalTok,
		},
	})
}

func emitSSEEvent(streamID, eventName string, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}
	var payload string
	if eventName != "" {
		payload = fmt.Sprintf("event: %s\ndata: %s\n\n", eventName, string(raw))
	} else {
		payload = fmt.Sprintf("data: %s\n\n", string(raw))
	}
	_, _ = callHost(methodHostStreamEmit, streamEmitRequest{
		StreamID: streamID,
		Payload:  []byte(payload),
	})
}

func emitAnthropicStream(streamID, modelID, content, reasoning string, toolCalls []openAIToolCall, usage map[string]int) {
	inTok, outTok, _ := usageCounts(usage)
	msgID := "msg_" + generateShortID()
	emitSSEEvent(streamID, "message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id":      msgID,
			"type":    "message",
			"role":    "assistant",
			"model":   modelID,
			"content": []any{},
			"usage":   map[string]int{"input_tokens": inTok, "output_tokens": 0},
		},
	})

	blockIdx := 0
	if strings.TrimSpace(reasoning) != "" {
		emitSSEEvent(streamID, "content_block_start", map[string]any{
			"type":          "content_block_start",
			"index":         blockIdx,
			"content_block": map[string]any{"type": "thinking", "thinking": ""},
		})
		emitSSEEvent(streamID, "content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": blockIdx,
			"delta": map[string]any{"type": "thinking_delta", "thinking": reasoning},
		})
		emitSSEEvent(streamID, "content_block_stop", map[string]any{"type": "content_block_stop", "index": blockIdx})
		blockIdx++
	}

	if strings.TrimSpace(content) != "" || len(toolCalls) == 0 {
		emitSSEEvent(streamID, "content_block_start", map[string]any{
			"type":          "content_block_start",
			"index":         blockIdx,
			"content_block": map[string]any{"type": "text", "text": ""},
		})
		if content != "" {
			emitSSEEvent(streamID, "content_block_delta", map[string]any{
				"type":  "content_block_delta",
				"index": blockIdx,
				"delta": map[string]any{"type": "text_delta", "text": content},
			})
		}
		emitSSEEvent(streamID, "content_block_stop", map[string]any{"type": "content_block_stop", "index": blockIdx})
		blockIdx++
	}

	for _, tc := range toolCalls {
		emitSSEEvent(streamID, "content_block_start", map[string]any{
			"type":  "content_block_start",
			"index": blockIdx,
			"content_block": map[string]any{
				"type":  "tool_use",
				"id":    tc.ID,
				"name":  tc.Function.Name,
				"input": map[string]any{},
			},
		})
		emitSSEEvent(streamID, "content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": blockIdx,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": tc.Function.Arguments},
		})
		emitSSEEvent(streamID, "content_block_stop", map[string]any{"type": "content_block_stop", "index": blockIdx})
		blockIdx++
	}

	stopReason := "end_turn"
	if len(toolCalls) > 0 {
		stopReason = "tool_use"
	}
	emitSSEEvent(streamID, "message_delta", map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": stopReason},
		"usage": map[string]int{"output_tokens": outTok},
	})
	emitSSEEvent(streamID, "message_stop", map[string]any{"type": "message_stop"})
}

func emitResponsesStream(streamID, modelID, content, reasoning string, toolCalls []openAIToolCall, usage map[string]int) {
	respID := "resp_" + generateShortID()
	emitSSEEvent(streamID, "response.created", map[string]any{
		"type": "response.created",
		"response": map[string]any{
			"id":     respID,
			"object": "response",
			"status": "in_progress",
			"model":  modelID,
		},
	})

	if content != "" {
		emitSSEEvent(streamID, "response.output_text.delta", map[string]any{
			"type":  "response.output_text.delta",
			"delta": content,
		})
	}
	for i, tc := range toolCalls {
		emitSSEEvent(streamID, "response.function_call_arguments.delta", map[string]any{
			"type":         "response.function_call_arguments.delta",
			"output_index": i,
			"call_id":      tc.ID,
			"name":         tc.Function.Name,
			"delta":        tc.Function.Arguments,
		})
	}

	rawResp, err := buildResponsesResponse(modelID, content, reasoning, toolCalls, usage)
	if err == nil {
		var respObj map[string]any
		if json.Unmarshal(rawResp, &respObj) == nil {
			respObj["id"] = respID
			emitSSEEvent(streamID, "response.completed", map[string]any{
				"type":     "response.completed",
				"response": respObj,
			})
		}
	}
}

func emitGeminiNativeStream(streamID, content, reasoning string, toolCalls []openAIToolCall, usage map[string]int) {
	raw, err := buildGeminiNativeResponse(content, reasoning, toolCalls, usage)
	if err != nil {
		return
	}
	_, _ = callHost(methodHostStreamEmit, streamEmitRequest{
		StreamID: streamID,
		Payload:  []byte("data: " + string(raw) + "\n\n"),
	})
}

// --- Incremental streaming helpers (for non-tool-call paths) ---

// Anthropic incremental streaming
func emitAnthropicStreamStart(streamID, modelID string, inTok int) {
	msgID := "msg_" + generateShortID()
	emitSSEEvent(streamID, "message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id":      msgID,
			"type":    "message",
			"role":    "assistant",
			"model":   modelID,
			"content": []any{},
			"usage":   map[string]int{"input_tokens": inTok, "output_tokens": 0},
		},
	})
}

func emitAnthropicStreamBlockStart(streamID string, index int, blockType string) {
	// blockType: "text" or "thinking"
	var contentBlock map[string]any
	if blockType == "thinking" {
		contentBlock = map[string]any{"type": "thinking", "thinking": ""}
	} else {
		contentBlock = map[string]any{"type": "text", "text": ""}
	}
	emitSSEEvent(streamID, "content_block_start", map[string]any{
		"type":          "content_block_start",
		"index":         index,
		"content_block": contentBlock,
	})
}

func emitAnthropicStreamBlockDelta(streamID string, index int, deltaType, text string) {
	// deltaType: "text_delta"/"text" or "thinking_delta"/"thinking"
	var delta map[string]any
	if deltaType == "thinking_delta" || deltaType == "thinking" {
		delta = map[string]any{"type": "thinking_delta", "thinking": text}
	} else {
		delta = map[string]any{"type": "text_delta", "text": text}
	}
	emitSSEEvent(streamID, "content_block_delta", map[string]any{
		"type":  "content_block_delta",
		"index": index,
		"delta": delta,
	})
}

func emitAnthropicStreamBlockStop(streamID string, index int) {
	emitSSEEvent(streamID, "content_block_stop", map[string]any{
		"type":  "content_block_stop",
		"index": index,
	})
}

func emitAnthropicStreamEnd(streamID, stopReason string, outTok int) {
	emitSSEEvent(streamID, "message_delta", map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": stopReason},
		"usage": map[string]int{"output_tokens": outTok},
	})
	emitSSEEvent(streamID, "message_stop", map[string]any{"type": "message_stop"})
}

// Responses incremental streaming
func emitResponsesStreamStart(streamID, modelID string) {
	respID := "resp_" + generateShortID()
	emitSSEEvent(streamID, "response.created", map[string]any{
		"type": "response.created",
		"response": map[string]any{
			"id":     respID,
			"object": "response",
			"status": "in_progress",
			"model":  modelID,
		},
	})
}

func emitResponsesStreamDelta(streamID, delta string) {
	emitSSEEvent(streamID, "response.output_text.delta", map[string]any{
		"type":  "response.output_text.delta",
		"delta": delta,
	})
}

func emitResponsesStreamEnd(streamID, modelID, content, reasoning string, toolCalls []openAIToolCall, usage map[string]int) {
	respID := "resp_" + generateShortID()
	rawResp, err := buildResponsesResponse(modelID, content, reasoning, toolCalls, usage)
	if err == nil {
		var respObj map[string]any
		if json.Unmarshal(rawResp, &respObj) == nil {
			respObj["id"] = respID
			emitSSEEvent(streamID, "response.completed", map[string]any{
				"type":     "response.completed",
				"response": respObj,
			})
		}
	}
}

// Gemini Native incremental streaming
func emitGeminiNativeStreamDelta(streamID, contentDelta, reasoningDelta string) {
	var parts []map[string]any
	if strings.TrimSpace(reasoningDelta) != "" {
		parts = append(parts, map[string]any{
			"text":    reasoningDelta,
			"thought": true,
		})
	}
	if strings.TrimSpace(contentDelta) != "" {
		parts = append(parts, map[string]any{"text": contentDelta})
	}
	if len(parts) == 0 {
		return
	}
	data := map[string]any{
		"candidates": []map[string]any{
			{
				"index": 0,
				"content": map[string]any{
					"role":  "model",
					"parts": parts,
				},
			},
		},
	}
	raw, _ := json.Marshal(data)
	_, _ = callHost(methodHostStreamEmit, streamEmitRequest{
		StreamID: streamID,
		Payload:  []byte("data: " + string(raw) + "\n\n"),
	})
}

func emitGeminiNativeStreamEnd(streamID string, usage map[string]int) {
	inTok, outTok, totalTok := usageCounts(usage)
	data := map[string]any{
		"candidates": []map[string]any{
			{
				"index":        0,
				"finishReason": "STOP",
			},
		},
		"usageMetadata": map[string]int{
			"promptTokenCount":     inTok,
			"candidatesTokenCount": outTok,
			"totalTokenCount":      totalTok,
		},
	}
	raw, _ := json.Marshal(data)
	_, _ = callHost(methodHostStreamEmit, streamEmitRequest{
		StreamID: streamID,
		Payload:  []byte("data: " + string(raw) + "\n\n"),
	})
}
