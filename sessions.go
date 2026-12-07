package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	convSessionMaxEntries = 512
	convSessionTTL        = 6 * time.Hour
)

type convSessionEntry struct {
	ClientKey string    `json:"client_key"`
	CID       string    `json:"cid"`
	RID       string    `json:"rid"`
	RCID      string    `json:"rcid"`
	ToolsHash string    `json:"tools_hash,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

type persistedSessionStore struct {
	Sessions       map[string]convSessionEntry `json:"sessions"`
	CIDToClientKey map[string]string           `json:"cid_to_client_key"`
	CIDToToolsHash map[string]string           `json:"cid_to_tools_hash,omitempty"`
}

var (
	convSessionMu            sync.Mutex
	convSessionCache         = make(map[string]convSessionEntry)
	cidToClientKey           = make(map[string]string)
	cidToToolsHash           = make(map[string]string)
	convSessionLoaded        bool
	sessionCacheFileOverride string
	sessionCacheDisableDisk  bool
)

func resolveSessionCachePath() string {
	if sessionCacheDisableDisk {
		return ""
	}
	if sessionCacheFileOverride != "" {
		return sessionCacheFileOverride
	}
	if cfg := currentConfig(); strings.TrimSpace(cfg.CookieCacheDir) != "" {
		return filepath.Join(strings.TrimSpace(cfg.CookieCacheDir), "sessions.json")
	}
	if cfgDir, err := os.UserConfigDir(); err == nil && cfgDir != "" {
		return filepath.Join(cfgDir, "cliproxy-gemini-web", "cache", "sessions.json")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".config", "cliproxy-gemini-web", "cache", "sessions.json")
	}
	return ""
}

func ensureSessionsLoadedLocked(now time.Time) {
	if convSessionLoaded {
		return
	}
	convSessionLoaded = true
	path := resolveSessionCachePath()
	if path == "" {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return
	}
	var store persistedSessionStore
	if err := json.Unmarshal(data, &store); err != nil {
		return
	}
	for fp, entry := range store.Sessions {
		if entry.CID == "" || now.Sub(entry.UpdatedAt) > convSessionTTL {
			continue
		}
		convSessionCache[fp] = entry
		if entry.ClientKey != "" {
			cidToClientKey[entry.CID] = entry.ClientKey
		}
		if entry.ToolsHash != "" {
			cidToToolsHash[entry.CID] = entry.ToolsHash
		}
	}
	for cid, key := range store.CIDToClientKey {
		if cid != "" && key != "" {
			if _, exists := cidToClientKey[cid]; !exists {
				cidToClientKey[cid] = key
			}
		}
	}
	for cid, hash := range store.CIDToToolsHash {
		if cid != "" && hash != "" {
			if _, exists := cidToToolsHash[cid]; !exists {
				cidToToolsHash[cid] = hash
			}
		}
	}
}

func saveSessionsLocked() {
	path := resolveSessionCachePath()
	if path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	store := persistedSessionStore{
		Sessions:       convSessionCache,
		CIDToClientKey: cidToClientKey,
		CIDToToolsHash: cidToToolsHash,
	}
	encoded, err := json.Marshal(store)
	if err != nil {
		return
	}
	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, encoded, 0o600); err != nil {
		return
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.WriteFile(path, encoded, 0o600)
		_ = os.Remove(tmpPath)
	}
}

func formatConversationID(cid, rid, rcid string) string {
	return cid + "|" + rid + "|" + rcid
}

func normalizeSessionModelKey(requested, defaultModel string) string {
	m := strings.TrimSpace(requested)
	if m == "" {
		m = strings.TrimSpace(defaultModel)
	}
	m = strings.ToLower(m)
	m = strings.TrimPrefix(m, "gemini-web/")
	return m
}

type canonicalToolCall struct {
	ID       string                    `json:"id"`
	Type     string                    `json:"type"`
	Function canonicalToolCallFunction `json:"function"`
}

type canonicalToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

func canonicalizeJSONArguments(raw json.RawMessage) string {
	normalized := normalizeArguments(raw)
	var val any
	if err := json.Unmarshal([]byte(normalized), &val); err == nil {
		if canonical, err := json.Marshal(val); err == nil {
			return string(canonical)
		}
	}
	return strings.TrimSpace(normalized)
}

func canonicalizeToolCalls(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" || trimmed == "[]" {
		return ""
	}
	var parsed []struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"function"`
	}
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil || len(parsed) == 0 {
		return compactJSON(trimmed)
	}
	canon := make([]canonicalToolCall, len(parsed))
	for i, tc := range parsed {
		typ := strings.TrimSpace(tc.Type)
		if typ == "" {
			typ = "function"
		}
		canon[i] = canonicalToolCall{
			ID:   strings.TrimSpace(tc.ID),
			Type: typ,
			Function: canonicalToolCallFunction{
				Name:      strings.TrimSpace(tc.Function.Name),
				Arguments: canonicalizeJSONArguments(tc.Function.Arguments),
			},
		}
	}
	encoded, err := json.Marshal(canon)
	if err != nil {
		return compactJSON(trimmed)
	}
	return string(encoded)
}

func canonicalMessageContent(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" || trimmed == `""` {
		return ""
	}
	content, err := messageContent(raw)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(content)
}

// transcriptFingerprint hashes ONLY model + canonical messages (not clientKey)
// so follow-up turns arriving via round-robin on a different account still match
// the original conversation and can be pinned back to its owning account.
func transcriptFingerprint(model string, messages []chatMessage) string {
	h := sha256.New()
	writePart := func(s string) {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}

	writePart(strings.ToLower(strings.TrimSpace(model)))

	for _, msg := range messages {
		role := strings.ToLower(strings.TrimSpace(msg.Role))
		if role == "" {
			role = "user"
		}
		writePart(role)
		writePart(strings.TrimSpace(msg.Name))
		writePart(strings.TrimSpace(msg.ToolCallID))
		writePart(canonicalMessageContent(msg.Content))
		writePart(canonicalizeToolCalls(msg.ToolCalls))
		h.Write([]byte{1})
	}

	return hex.EncodeToString(h.Sum(nil))
}

const maxAssistantLookback = 6

func lookupAutoSession(model string, messages []chatMessage) (pinnedClientKey string, metadata []any, convID string, matchedIdx int, ok bool) {
	if len(messages) < 2 {
		return "", nil, "", -1, false
	}

	now := time.Now()
	convSessionMu.Lock()
	ensureSessionsLoadedLocked(now)
	convSessionMu.Unlock()

	checked := 0
	for i := len(messages) - 2; i >= 0 && checked < maxAssistantLookback; i-- {
		if !strings.EqualFold(strings.TrimSpace(messages[i].Role), "assistant") {
			continue
		}
		checked++
		fp := transcriptFingerprint(model, messages[:i+1])

		convSessionMu.Lock()
		entry, found := convSessionCache[fp]
		if found && now.Sub(entry.UpdatedAt) > convSessionTTL {
			delete(convSessionCache, fp)
			found = false
		}
		convSessionMu.Unlock()

		if found && entry.CID != "" {
			return entry.ClientKey, []any{entry.CID, entry.RID, entry.RCID}, formatConversationID(entry.CID, entry.RID, entry.RCID), i, true
		}
	}

	return "", nil, "", -1, false
}

func lookupClientKeyByCID(cid string) (string, bool) {
	cid = strings.TrimSpace(cid)
	if cid == "" {
		return "", false
	}
	convSessionMu.Lock()
	ensureSessionsLoadedLocked(time.Now())
	key, ok := cidToClientKey[cid]
	convSessionMu.Unlock()
	if !ok || key == "" {
		return "", false
	}
	return key, true
}

func toolsSpecHash(tools []json.RawMessage) string {
	if len(tools) == 0 {
		return ""
	}
	h := sha256.New()
	for _, t := range tools {
		h.Write([]byte(compactJSON(string(t))))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func lookupToolsHashByCID(cid string) string {
	cid = strings.TrimSpace(cid)
	if cid == "" {
		return ""
	}
	convSessionMu.Lock()
	ensureSessionsLoadedLocked(time.Now())
	hash := cidToToolsHash[cid]
	convSessionMu.Unlock()
	return hash
}

func storeAutoSession(clientKey, model string, priorMessages []chatMessage, assistantContent string, toolCalls []openAIToolCall, cid, rid, rcid, toolsHash string) {
	cid = strings.TrimSpace(cid)
	if cid == "" {
		return
	}
	clientKey = strings.TrimSpace(clientKey)
	toolsHash = strings.TrimSpace(toolsHash)

	assistantMsg := chatMessage{Role: "assistant"}
	if trimmed := strings.TrimSpace(assistantContent); trimmed != "" {
		if encoded, err := json.Marshal(trimmed); err == nil {
			assistantMsg.Content = encoded
		}
	}
	if len(toolCalls) > 0 {
		if encoded, err := json.Marshal(toolCalls); err == nil {
			assistantMsg.ToolCalls = encoded
		}
	}

	all := make([]chatMessage, 0, len(priorMessages)+1)
	all = append(all, priorMessages...)
	all = append(all, assistantMsg)

	fp := transcriptFingerprint(model, all)
	now := time.Now()

	convSessionMu.Lock()
	defer convSessionMu.Unlock()

	ensureSessionsLoadedLocked(now)

	if len(convSessionCache) >= convSessionMaxEntries {
		for k, v := range convSessionCache {
			if now.Sub(v.UpdatedAt) > convSessionTTL {
				delete(convSessionCache, k)
			}
		}
	}
	for len(convSessionCache) >= convSessionMaxEntries {
		var oldestKey string
		var oldestTime time.Time
		for k, v := range convSessionCache {
			if oldestKey == "" || v.UpdatedAt.Before(oldestTime) {
				oldestKey = k
				oldestTime = v.UpdatedAt
			}
		}
		if oldestKey == "" {
			break
		}
		delete(convSessionCache, oldestKey)
	}

	convSessionCache[fp] = convSessionEntry{
		ClientKey: clientKey,
		CID:       cid,
		RID:       strings.TrimSpace(rid),
		RCID:      strings.TrimSpace(rcid),
		ToolsHash: toolsHash,
		UpdatedAt: now,
	}
	if clientKey != "" {
		cidToClientKey[cid] = clientKey
	}
	if toolsHash != "" {
		cidToToolsHash[cid] = toolsHash
	}
	saveSessionsLocked()
}

func resolveSessionAffinity(cfg pluginConfig, chatReq *chatCompletionRequest, client *Client, clientKey, sessionModelKey string) (*Client, string, []interface{}, int, bool) {
	reqToolsHash := ""
	if tcMode, _ := parseToolChoice(chatReq.ToolChoice); len(chatReq.Tools) > 0 && tcMode != "none" {
		reqToolsHash = toolsSpecHash(chatReq.Tools)
	}

	// Case B: explicit conversation_id affinity
	if chatReq.ConversationID != "" {
		var metadata []interface{}
		parts := strings.Split(chatReq.ConversationID, "|")
		if len(parts) >= 3 {
			metadata = []interface{}{parts[0], parts[1], parts[2]}
		}
		toolsAlreadyDeclared := false
		if len(metadata) > 0 {
			if cid, _ := metadata[0].(string); cid != "" {
				if pinnedKey, ok := lookupClientKeyByCID(cid); ok && pinnedKey != clientKey {
					if pinnedClient, found := getPooledClientByKey(pinnedKey); found && pinnedClient != nil && pinnedClient.IsHealthy() && !isClientRateLimited(pinnedKey) {
						client = pinnedClient
						clientKey = pinnedKey
					}
				}
				if reqToolsHash != "" && lookupToolsHashByCID(cid) == reqToolsHash {
					toolsAlreadyDeclared = true
				}
			}
		}
		return client, clientKey, metadata, -1, toolsAlreadyDeclared
	}

	// Case A: auto transcript affinity
	if !cfg.TemporaryChats {
		if pinnedKey, autoMeta, autoConvID, matchedIdx, ok := lookupAutoSession(sessionModelKey, chatReq.Messages); ok {
			toolsAlreadyDeclared := false
			if len(autoMeta) > 0 {
				if cid, _ := autoMeta[0].(string); cid != "" && reqToolsHash != "" && lookupToolsHashByCID(cid) == reqToolsHash {
					toolsAlreadyDeclared = true
				}
			}
			if pinnedKey == clientKey {
				chatReq.ConversationID = autoConvID
				return client, clientKey, autoMeta, matchedIdx, toolsAlreadyDeclared
			}
			if pinnedClient, found := getPooledClientByKey(pinnedKey); found && pinnedClient != nil && pinnedClient.IsHealthy() && !isClientRateLimited(pinnedKey) {
				chatReq.ConversationID = autoConvID
				return pinnedClient, pinnedKey, autoMeta, matchedIdx, toolsAlreadyDeclared
			}
			// Owning account is unavailable or rate-limited; fall back to host-selected
			// client with full messages[] history so the conversation continues smoothly.
		}
	}

	return client, clientKey, nil, -1, false
}
