package main

import (
	"context"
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
	convSessionIdleTTL    = 6 * time.Hour
	convSessionOneshotTTL = 30 * time.Minute
)

type convSessionEntry struct {
	ClientKey string    `json:"client_key"`
	CID       string    `json:"cid"`
	RID       string    `json:"rid"`
	RCID      string    `json:"rcid"`
	ToolsHash string    `json:"tools_hash,omitempty"`
	HasTools  bool      `json:"has_tools,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

type evictedSession struct {
	ClientKey string
	CID       string
}

type persistedSessionStore struct {
	Sessions       map[string]convSessionEntry `json:"sessions"`
	CIDToClientKey map[string]string           `json:"cid_to_client_key"`
	CIDToToolsHash map[string]string           `json:"cid_to_tools_hash,omitempty"`
}

var (
	convSessionMu            sync.Mutex
	convSessionCache         = make(map[string]convSessionEntry)
	emptyRetryCache          = make(map[string]convSessionEntry)
	cidToClientKey           = make(map[string]string)
	cidToToolsHash           = make(map[string]string)
	convSessionLoaded        bool
	sessionCacheFileOverride string
	sessionCacheDisableDisk  bool
)

func parseSessionDuration(raw string, fallback time.Duration) time.Duration {
	if raw = strings.TrimSpace(raw); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return d
		}
	}
	return fallback
}

func entryTTL(entry convSessionEntry, cfg pluginConfig) time.Duration {
	if entry.HasTools {
		return parseSessionDuration(cfg.SessionIdleTTL, convSessionIdleTTL)
	}
	return parseSessionDuration(cfg.SessionOneshotTTL, convSessionOneshotTTL)
}

func sessionMaxEntries(cfg pluginConfig) int {
	if cfg.SessionCacheSize >= 16 {
		return cfg.SessionCacheSize
	}
	return convSessionMaxEntries
}

func evictSessionCacheLocked(now time.Time, cfg pluginConfig, targetMax int) bool {
	changed := false
	var evicted []evictedSession

	// Evict expired entries from convSessionCache
	for k, v := range convSessionCache {
		if now.Sub(v.UpdatedAt) > entryTTL(v, cfg) {
			if cfg.AutoDeleteExpiredSessions && v.CID != "" && v.ClientKey != "" {
				evicted = append(evicted, evictedSession{ClientKey: v.ClientKey, CID: v.CID})
			}
			delete(convSessionCache, k)
			changed = true
		}
	}

	// Evict expired entries from emptyRetryCache
	emptyTTL := parseSessionDuration(cfg.SessionIdleTTL, convSessionIdleTTL)
	for k, v := range emptyRetryCache {
		if now.Sub(v.UpdatedAt) > emptyTTL {
			if cfg.AutoDeleteExpiredSessions && v.CID != "" && v.ClientKey != "" {
				evicted = append(evicted, evictedSession{ClientKey: v.ClientKey, CID: v.CID})
			}
			delete(emptyRetryCache, k)
		}
	}

	// LRU/oneshot-first eviction when over capacity
	for len(convSessionCache) > targetMax {
		var oldestOneshotKey string
		var oldestOneshotTime time.Time
		var oldestAgentKey string
		var oldestAgentTime time.Time
		for k, v := range convSessionCache {
			if !v.HasTools {
				if oldestOneshotKey == "" || v.UpdatedAt.Before(oldestOneshotTime) {
					oldestOneshotKey = k
					oldestOneshotTime = v.UpdatedAt
				}
			} else {
				if oldestAgentKey == "" || v.UpdatedAt.Before(oldestAgentTime) {
					oldestAgentKey = k
					oldestAgentTime = v.UpdatedAt
				}
			}
		}
		evictKey := oldestOneshotKey
		if evictKey == "" {
			evictKey = oldestAgentKey
		}
		if evictKey == "" {
			break
		}
		if cfg.AutoDeleteExpiredSessions {
			if entry, ok := convSessionCache[evictKey]; ok && entry.CID != "" && entry.ClientKey != "" {
				evicted = append(evicted, evictedSession{ClientKey: entry.ClientKey, CID: entry.CID})
			}
		}
		delete(convSessionCache, evictKey)
		changed = true
	}

	// Schedule async deletion of evicted conversations (outside the lock)
	if len(evicted) > 0 {
		go scheduleEvictedSessionDeletions(evicted)
	}

	return changed
}

func enforceSessionCacheLimit(cfg pluginConfig) {
	convSessionMu.Lock()
	defer convSessionMu.Unlock()
	if !convSessionLoaded {
		return
	}
	if evictSessionCacheLocked(time.Now(), cfg, sessionMaxEntries(cfg)) {
		saveSessionsLocked()
	}
}

func scheduleEvictedSessionDeletions(evicted []evictedSession) {
	clients := getAllClients()
	for _, es := range evicted {
		client, ok := clients[es.ClientKey]
		if !ok || client == nil || client.anonymous {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		_ = client.DeleteConversation(ctx, es.CID)
		cancel()
	}
}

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
	cfg := currentConfig()
	for fp, entry := range store.Sessions {
		if !entry.HasTools && entry.ToolsHash != "" {
			entry.HasTools = true
		}
		if entry.CID == "" || now.Sub(entry.UpdatedAt) > entryTTL(entry, cfg) {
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

	cfg := currentConfig()
	checked := 0
	for i := len(messages) - 2; i >= 0 && checked < maxAssistantLookback; i-- {
		if !strings.EqualFold(strings.TrimSpace(messages[i].Role), "assistant") {
			continue
		}
		checked++
		fp := transcriptFingerprint(model, messages[:i+1])

		convSessionMu.Lock()
		entry, found := convSessionCache[fp]
		if found && now.Sub(entry.UpdatedAt) > entryTTL(entry, cfg) {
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
	cfg := currentConfig()
	maxEntries := sessionMaxEntries(cfg)

	convSessionMu.Lock()
	defer convSessionMu.Unlock()

	ensureSessionsLoadedLocked(now)

	if len(convSessionCache) >= maxEntries {
		evictSessionCacheLocked(now, cfg, maxEntries-1)
	}

	convSessionCache[fp] = convSessionEntry{
		ClientKey: clientKey,
		CID:       cid,
		RID:       strings.TrimSpace(rid),
		RCID:      strings.TrimSpace(rcid),
		ToolsHash: toolsHash,
		HasTools:  toolsHash != "",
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

func storeEmptyRetrySession(clientKey, model string, submittedMessages []chatMessage, cid, rid, rcid, toolsHash string) {
	cid = strings.TrimSpace(cid)
	if cid == "" || len(submittedMessages) == 0 {
		return
	}
	clientKey = strings.TrimSpace(clientKey)
	toolsHash = strings.TrimSpace(toolsHash)
	fp := transcriptFingerprint(model, submittedMessages)
	now := time.Now()

	convSessionMu.Lock()
	defer convSessionMu.Unlock()

	ensureSessionsLoadedLocked(now)
	emptyRetryCache[fp] = convSessionEntry{
		ClientKey: clientKey,
		CID:       cid,
		RID:       strings.TrimSpace(rid),
		RCID:      strings.TrimSpace(rcid),
		ToolsHash: toolsHash,
		HasTools:  toolsHash != "",
		UpdatedAt: now,
	}
	if clientKey != "" {
		cidToClientKey[cid] = clientKey
	}
	if toolsHash != "" {
		cidToToolsHash[cid] = toolsHash
	}
}

func resolveSessionAffinity(cfg pluginConfig, chatReq *chatCompletionRequest, client *Client, clientKey, sessionModelKey string) (*Client, string, []interface{}, int, bool, bool) {
	reqToolsHash := ""
	if tcMode, _ := parseToolChoice(chatReq.ToolChoice); len(chatReq.Tools) > 0 && tcMode != "none" {
		reqToolsHash = toolsSpecHash(chatReq.Tools)
	}

	// Empty-response one-shot session recovery (exact submitted transcript match)
	if !cfg.TemporaryChats && chatReq.ConversationID == "" && len(chatReq.Messages) > 0 {
		fp := transcriptFingerprint(sessionModelKey, chatReq.Messages)
		now := time.Now()
		emptyTTL := parseSessionDuration(cfg.SessionIdleTTL, convSessionIdleTTL)

		convSessionMu.Lock()
		ensureSessionsLoadedLocked(now)
		entry, found := emptyRetryCache[fp]
		if found && now.Sub(entry.UpdatedAt) > emptyTTL {
			delete(emptyRetryCache, fp)
			found = false
		}
		convSessionMu.Unlock()

		if found && entry.CID != "" {
			var selectedClient *Client
			var selectedKey string
			usable := false
			if entry.ClientKey == clientKey {
				selectedClient = client
				selectedKey = clientKey
				usable = true
			} else if entry.ClientKey != "" {
				if pinnedClient, ok := getPooledClientByKey(entry.ClientKey); ok && pinnedClient != nil && pinnedClient.IsHealthy() && !isClientRateLimited(entry.ClientKey) {
					selectedClient = pinnedClient
					selectedKey = entry.ClientKey
					usable = true
				}
			}
			if usable {
				convSessionMu.Lock()
				delete(emptyRetryCache, fp)
				convSessionMu.Unlock()

				chatReq.ConversationID = formatConversationID(entry.CID, entry.RID, entry.RCID)
				lastAssistantIdx := -1
				for i := len(chatReq.Messages) - 1; i >= 0; i-- {
					if strings.EqualFold(strings.TrimSpace(chatReq.Messages[i].Role), "assistant") {
						lastAssistantIdx = i
						break
					}
				}
				toolsAlreadyDeclared := reqToolsHash != "" && (entry.ToolsHash == reqToolsHash || lookupToolsHashByCID(entry.CID) == reqToolsHash)
				return selectedClient, selectedKey, []interface{}{entry.CID, entry.RID, entry.RCID}, lastAssistantIdx, toolsAlreadyDeclared, true
			}
		}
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
		return client, clientKey, metadata, -1, toolsAlreadyDeclared, false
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
				return client, clientKey, autoMeta, matchedIdx, toolsAlreadyDeclared, false
			}
			if pinnedClient, found := getPooledClientByKey(pinnedKey); found && pinnedClient != nil && pinnedClient.IsHealthy() && !isClientRateLimited(pinnedKey) {
				chatReq.ConversationID = autoConvID
				return pinnedClient, pinnedKey, autoMeta, matchedIdx, toolsAlreadyDeclared, false
			}
			// Owning account is unavailable or rate-limited; fall back to host-selected
			// client with full messages[] history so the conversation continues smoothly.
		}
	}

	return client, clientKey, nil, -1, false, false
}
