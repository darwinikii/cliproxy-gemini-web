package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"
)

type GeminiUsagePool struct {
	PoolType         string  `json:"poolType"`
	PercentageUsed   float64 `json:"percentageUsed"`
	RemainingCredits string  `json:"remainingCredits"`
	TotalCredits     string  `json:"totalCredits,omitempty"`
	GXU              *struct {
		WindowRefreshesAt string `json:"windowRefreshesAt"`
	} `json:"gxu,omitempty"`
}

type GeminiUsageInfo struct {
	SubscriptionTier string            `json:"subscriptionTier"`
	Pools            []GeminiUsagePool `json:"pools"`
	Throttled        bool              `json:"throttled,omitempty"`
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func extractUsageInfoFromText(text string) (*GeminiUsageInfo, bool) {
	const marker = `"getUsageInfo":`
	search := text
	for {
		idx := strings.Index(search, marker)
		if idx < 0 {
			return nil, false
		}
		after := search[idx+len(marker):]
		brace := strings.IndexByte(after, '{')
		if brace < 0 {
			return nil, false
		}
		if end := jsonValueEnd(after, brace); end > brace {
			var info GeminiUsageInfo
			if err := json.Unmarshal([]byte(after[brace:end]), &info); err == nil && len(info.Pools) > 0 {
				return &info, true
			}
		}
		search = after[brace+1:]
	}
}

func parseGeminiUsageHTML(html string) (*GeminiUsageInfo, bool) {
	// 1. Scan <script ... data-bg3-relay-preload ...> JSON blocks
	const preloadAttr = "data-bg3-relay-preload"
	rest := html
	for {
		attrIdx := strings.Index(rest, preloadAttr)
		if attrIdx < 0 {
			break
		}
		openEnd := strings.IndexByte(rest[attrIdx:], '>')
		if openEnd < 0 {
			break
		}
		bodyStart := attrIdx + openEnd + 1
		closeIdx := strings.Index(rest[bodyStart:], "</script>")
		if closeIdx < 0 {
			break
		}
		scriptBody := strings.TrimSpace(rest[bodyStart : bodyStart+closeIdx])
		rest = rest[bodyStart+closeIdx+len("</script>"):]

		var preload struct {
			Events []struct {
				Kind  string `json:"kind"`
				Chunk string `json:"chunk"`
			} `json:"events"`
		}
		if err := json.Unmarshal([]byte(scriptBody), &preload); err == nil && len(preload.Events) > 0 {
			var chunks strings.Builder
			for _, ev := range preload.Events {
				if ev.Chunk != "" {
					chunks.WriteString(ev.Chunk)
				}
			}
			if info, ok := extractUsageInfoFromText(chunks.String()); ok {
				return info, true
			}
		}
		if info, ok := extractUsageInfoFromText(scriptBody); ok {
			return info, true
		}
	}

	// 2. Fallback: unescaped "getUsageInfo": directly in HTML
	if info, ok := extractUsageInfoFromText(html); ok {
		return info, true
	}

	// 3. Fallback: escaped \"getUsageInfo\": inside a JS/JSON string literal
	const escapedMarker = `\"getUsageInfo\":`
	if idx := strings.Index(html, escapedMarker); idx >= 0 {
		snippet := html[idx:]
		if len(snippet) > 65536 {
			snippet = snippet[:65536]
		}
		unescaped := strings.ReplaceAll(snippet, `\"`, `"`)
		unescaped = strings.ReplaceAll(unescaped, `\\`, `\`)
		if info, ok := extractUsageInfoFromText(unescaped); ok {
			return info, true
		}
	}

	return nil, false
}

func geminiFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case json.Number:
		f, err := strconv.ParseFloat(string(n), 64)
		return f, err == nil
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	default:
		return 0, false
	}
}

func collectUsageRPCRecords(value any, records *[][]any) {
	items, ok := value.([]any)
	if !ok {
		return
	}
	if len(items) >= 3 {
		if tag, _ := items[0].(string); tag == "wrb.fr" {
			if rpcID, _ := items[1].(string); rpcID == "jSf9Qc" {
				*records = append(*records, items)
				return
			}
		}
	}
	for _, item := range items {
		collectUsageRPCRecords(item, records)
	}
}

func extractRPCTimestamp(row []any) string {
	outer, ok := geminiArrayValue(row, 3).([]any)
	if !ok || len(outer) == 0 {
		return ""
	}
	tsArr, ok := outer[0].([]any)
	if !ok || len(tsArr) == 0 {
		return ""
	}
	secF, ok := geminiFloat(geminiArrayValue(tsArr, 0))
	if !ok || secF <= 0 {
		return ""
	}
	nsecF, _ := geminiFloat(geminiArrayValue(tsArr, 1))
	return time.Unix(int64(secF), int64(nsecF)).UTC().Format(time.RFC3339)
}

func parseGeminiUsageRPC(body []byte) (*GeminiUsageInfo, bool) {
	trimmed := bytes.TrimSpace(body)
	trimmed = bytes.TrimPrefix(trimmed, []byte(")]}'"))
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()

	var records [][]any
	for {
		var value any
		if err := decoder.Decode(&value); err != nil {
			if err == io.EOF {
				break
			}
			continue
		}
		collectUsageRPCRecords(value, &records)
	}

	for _, record := range records {
		var payload []any
		switch v := geminiArrayValue(record, 2).(type) {
		case string:
			d := json.NewDecoder(strings.NewReader(v))
			d.UseNumber()
			if err := d.Decode(&payload); err != nil {
				continue
			}
		case []any:
			payload = v
		default:
			continue
		}

		tierName := ""
		if tierCode, ok := geminiInteger(geminiArrayValue(payload, 0)); ok {
			switch tierCode {
			case 1:
				tierName = "Free"
			case 2:
				tierName = "Pro"
			case 3, 6:
				tierName = "Ultra"
			case 4:
				tierName = "Plus"
			}
		}

		rows, _ := geminiArrayValue(payload, 1).([]any)
		var pools []GeminiUsagePool
		var credits string

		for _, rawRow := range rows {
			row, ok := rawRow.([]any)
			if !ok {
				continue
			}
			kind, ok := geminiInteger(geminiArrayValue(row, 2))
			if !ok {
				continue
			}
			switch kind {
			case 1, 2:
				pctUsed, _ := geminiFloat(geminiArrayValue(row, 1))
				poolType := "GXU_FIVE_HOURLY"
				if kind == 2 {
					poolType = "GXU_WEEKLY"
				}
				rem, okRem := geminiFloat(geminiArrayValue(row, 0))
				limit, okLimit := geminiFloat(geminiArrayValue(row, 6))
				pool := GeminiUsagePool{
					PoolType:       poolType,
					PercentageUsed: pctUsed,
				}
				if okRem {
					if okLimit && limit > 0 {
						pool.RemainingCredits = fmt.Sprintf("%.0f/%.0f", rem, limit)
						pool.TotalCredits = fmt.Sprintf("%.0f", limit)
					} else {
						pool.RemainingCredits = fmt.Sprintf("%.0f", rem)
					}
				}
				if ts := extractRPCTimestamp(row); ts != "" {
					pool.GXU = &struct {
						WindowRefreshesAt string `json:"windowRefreshesAt"`
					}{WindowRefreshesAt: ts}
				}
				pools = append(pools, pool)
			case 3:
				if val, ok := geminiFloat(geminiArrayValue(row, 0)); ok {
					credits = fmt.Sprintf("%.0f", val)
				}
			}
		}

		if credits != "" {
			for i := range pools {
				if pools[i].RemainingCredits == "" {
					pools[i].RemainingCredits = credits
				}
			}
		}
		if len(pools) > 0 {
			throttled, _ := geminiArrayValue(payload, 2).(bool)
			return &GeminiUsageInfo{
				SubscriptionTier: tierName,
				Pools:            pools,
				Throttled:        throttled,
			}, true
		}
	}

	return nil, false
}

const defaultRateLimitCooldown = 15 * time.Minute

// Quota provider wire types (CLIProxyAPI's pluginapi.Quota* structs).
type quotaDescribeResponse struct {
	SupportedProviders []string `json:"supported_providers,omitempty"`
	DisplayName        string   `json:"display_name,omitempty"`
	SupportsReset      bool     `json:"supports_reset,omitempty"`
}

// quotaFetchRequest is the subset of pluginapi.QuotaFetchRequest needed to pick the account.
type quotaFetchRequest struct {
	Metadata map[string]any `json:"metadata,omitempty"`
}

type quotaFetchResponse struct {
	Groups []quotaGroup `json:"groups,omitempty"`
}

type quotaGroup struct {
	DisplayName string        `json:"displayName,omitempty"`
	Buckets     []quotaBucket `json:"buckets,omitempty"`
}

type quotaBucket struct {
	Window            string  `json:"window,omitempty"`
	RemainingFraction float64 `json:"remainingFraction"`
	ResetTime         string  `json:"resetTime,omitempty"`
	Description       string  `json:"description,omitempty"`
}

type quotaResetResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message,omitempty"`
}

type accountQuotaState struct {
	DowngradedUntil  map[string]time.Time
	RateLimitedUntil time.Time
	RateLimitedModel string
}

type quotaSnapshot struct {
	Tier             string            `json:"tier"`
	Policy           string            `json:"policy,omitempty"`
	RateLimited      bool              `json:"rate_limited"`
	RateLimitedUntil string            `json:"rate_limited_until,omitempty"`
	DowngradedModels map[string]string `json:"downgraded_models,omitempty"`
}

var (
	quotaTrackerMu sync.RWMutex
	quotaTracker   = make(map[string]*accountQuotaState)
)

func getOrCreateQuotaStateLocked(clientKey string) *accountQuotaState {
	if clientKey == "" {
		clientKey = "default"
	}
	state, ok := quotaTracker[clientKey]
	if !ok {
		state = &accountQuotaState{
			DowngradedUntil: make(map[string]time.Time),
		}
		quotaTracker[clientKey] = state
	}
	return state
}

func pruneQuotaStateLocked(state *accountQuotaState, now time.Time) {
	for model, until := range state.DowngradedUntil {
		if !until.After(now) {
			delete(state.DowngradedUntil, model)
		}
	}
	if !state.RateLimitedUntil.IsZero() && !state.RateLimitedUntil.After(now) {
		state.RateLimitedUntil = time.Time{}
		state.RateLimitedModel = ""
	}
}

func normalizeModelName(model string) string {
	model = strings.TrimSpace(model)
	if model == "" {
		return ""
	}
	model = strings.ToLower(model)
	// Strip trailing thinking-level words
	model = strings.TrimSuffix(model, " low")
	model = strings.TrimSuffix(model, " medium")
	model = strings.TrimSuffix(model, " high")
	model = strings.TrimSuffix(model, " thinking")
	model = strings.TrimSuffix(model, " max")
	// Replace spaces with hyphens
	model = strings.ReplaceAll(model, " ", "-")
	// Prepend "gemini-" if not already present
	if !strings.HasPrefix(model, "gemini-") {
		model = "gemini-" + model
	}
	return model
}

func recordQuotaSuccess(clientKey, requestedModel, actualModel string, _ int) {
	reqNorm := normalizeModelName(requestedModel)
	actNorm := normalizeModelName(actualModel)
	if reqNorm == "" || actNorm == "" ||
		strings.EqualFold(reqNorm, geminiAutoModelID) ||
		strings.EqualFold(reqNorm, actNorm) {
		return
	}

	now := time.Now().UTC()
	quotaTrackerMu.Lock()
	defer quotaTrackerMu.Unlock()

	state := getOrCreateQuotaStateLocked(clientKey)
	pruneQuotaStateLocked(state, now)
	state.DowngradedUntil[reqNorm] = now.Add(defaultRateLimitCooldown)
}

func recordQuotaRateLimit(clientKey, model string, retryAfter time.Duration) {
	now := time.Now().UTC()
	if retryAfter <= 0 {
		retryAfter = defaultRateLimitCooldown
	}

	quotaTrackerMu.Lock()
	defer quotaTrackerMu.Unlock()

	state := getOrCreateQuotaStateLocked(clientKey)
	pruneQuotaStateLocked(state, now)
	until := now.Add(retryAfter)
	if until.After(state.RateLimitedUntil) {
		state.RateLimitedUntil = until
		state.RateLimitedModel = strings.TrimSpace(model)
	}
}

func resetQuotaCooldowns(clientKey string) {
	quotaTrackerMu.Lock()
	defer quotaTrackerMu.Unlock()

	if strings.TrimSpace(clientKey) == "" {
		for _, state := range quotaTracker {
			state.RateLimitedUntil = time.Time{}
			state.RateLimitedModel = ""
			state.DowngradedUntil = make(map[string]time.Time)
		}
		return
	}

	if state, ok := quotaTracker[clientKey]; ok {
		state.RateLimitedUntil = time.Time{}
		state.RateLimitedModel = ""
		state.DowngradedUntil = make(map[string]time.Time)
	}
}

func isClientRateLimited(clientKey string) bool {
	if clientKey == "" {
		clientKey = "default"
	}
	now := time.Now().UTC()
	quotaTrackerMu.RLock()
	state, ok := quotaTracker[clientKey]
	limited := ok && state.RateLimitedUntil.After(now)
	quotaTrackerMu.RUnlock()
	return limited
}

func getQuotaSnapshot(clientKey string, client *Client, anonymous bool) quotaSnapshot {
	now := time.Now().UTC()
	snap := quotaSnapshot{
		Tier: "Free",
	}

	if anonymous {
		snap.Tier = "Anonymous"
	} else if client != nil {
		tier, policy := client.GetAccountTier()
		if tier != "" {
			snap.Tier = tier
		}
		snap.Policy = policy
	} else {
		snap.Tier = "Unknown"
	}

	if clientKey == "" {
		clientKey = "default"
	}

	quotaTrackerMu.RLock()
	state, ok := quotaTracker[clientKey]
	if ok {
		if state.RateLimitedUntil.After(now) {
			snap.RateLimited = true
			snap.RateLimitedUntil = state.RateLimitedUntil.UTC().Format(time.RFC3339)
		}
		for model, until := range state.DowngradedUntil {
			if until.After(now) {
				if snap.DowngradedModels == nil {
					snap.DowngradedModels = make(map[string]string)
				}
				snap.DowngradedModels[model] = until.UTC().Format(time.RFC3339)
			}
		}
	}
	quotaTrackerMu.RUnlock()

	return snap
}

func buildQuotaForClient(ctx context.Context, clientKey string, client *Client) quotaFetchResponse {
	anonymous := client != nil && client.anonymous
	snap := getQuotaSnapshot(clientKey, client, anonymous)

	var groups []quotaGroup

	if client != nil && !client.anonymous {
		if ctx == nil {
			ctx = context.Background()
		}
		usageCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		usageInfo, _ := client.FetchUsageInfo(usageCtx)
		cancel()
		if usageInfo != nil && len(usageInfo.Pools) > 0 {
			usageBuckets := make([]quotaBucket, 0, len(usageInfo.Pools))
			for _, p := range usageInfo.Pools {
				window := p.PoolType
				label := p.PoolType
				switch p.PoolType {
				case "GXU_FIVE_HOURLY":
					window = "5h"
					label = "5-Hour Limit"
				case "GXU_WEEKLY":
					window = "weekly"
					label = "Weekly Limit"
				}
				resetTime := ""
				if p.GXU != nil {
					resetTime = p.GXU.WindowRefreshesAt
				}
				usageBuckets = append(usageBuckets, quotaBucket{
					Window:            window,
					RemainingFraction: clamp01(1.0 - p.PercentageUsed),
					ResetTime:         resetTime,
					Description:       fmt.Sprintf("%s — %.1f%% used (%s credits left)", label, p.PercentageUsed*100, p.RemainingCredits),
				})
			}
			groupName := "Gemini Web — Usage Limits"
			if snap.Tier != "" && snap.Tier != "Unknown" {
				groupName = fmt.Sprintf("Gemini Web — %s", snap.Tier)
			}
			groups = append(groups, quotaGroup{
				DisplayName: groupName,
				Buckets:     usageBuckets,
			})
		}
	}

	var alertBuckets []quotaBucket
	if snap.RateLimited {
		alertBuckets = append(alertBuckets, quotaBucket{
			Window:            "Rate-Limited",
			RemainingFraction: 0.0,
			ResetTime:         snap.RateLimitedUntil,
			Description:       "Rate-Limited",
		})
	} else if client != nil && !client.anonymous && !client.IsHealthy() {
		alertBuckets = append(alertBuckets, quotaBucket{
			Window:            "Unhealthy",
			RemainingFraction: 0.0,
			Description:       "Session unhealthy — refresh cookies",
		})
	}
	for id, resetAt := range snap.DowngradedModels {
		alertBuckets = append(alertBuckets, quotaBucket{
			Window:            id,
			RemainingFraction: 0.0,
			ResetTime:         resetAt,
			Description:       fmt.Sprintf("%s — Downgraded (quota exhausted)", id),
		})
	}
	if len(alertBuckets) > 0 {
		displayName := "Gemini Web — Alerts"
		if len(groups) == 0 {
			displayName = "Gemini Web — Status"
		}
		groups = append(groups, quotaGroup{
			DisplayName: displayName,
			Buckets:     alertBuckets,
		})
	}

	if len(groups) == 0 {
		tierDesc := fmt.Sprintf("Tier: %s", snap.Tier)
		if snap.Policy != "" {
			tierDesc += fmt.Sprintf(" (%s)", snap.Policy)
		}
		groups = append(groups, quotaGroup{
			DisplayName: "Gemini Web — Status",
			Buckets: []quotaBucket{
				{
					Window:            "Status",
					RemainingFraction: 1.0,
					Description:       tierDesc,
				},
			},
		})
	}

	return quotaFetchResponse{Groups: groups}
}

func isRateLimitError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "429") ||
		strings.Contains(msg, "rate limit") ||
		strings.Contains(msg, "too many requests") ||
		strings.Contains(msg, "quota")
}

// classifyBardError inspects the BardErrorInfo message and classifies the error type.
// Returns (isAuth, isRateLimit, isTransient).
func classifyBardError(err *bardError) (isAuth, isRateLimit, isTransient bool) {
	if err == nil {
		return false, false, false
	}
	msg := strings.ToLower(err.msg)

	// Auth/session errors
	if strings.Contains(msg, "snlm0e") ||
		strings.Contains(msg, "1013") ||
		strings.Contains(msg, "1033") ||
		strings.Contains(msg, "unauthenticated") ||
		strings.Contains(msg, "session") ||
		strings.Contains(msg, "expired") ||
		strings.Contains(msg, "invalid_at") {
		isAuth = true
		return
	}

	// Rate limit errors
	if isRateLimitError(err) ||
		strings.Contains(msg, "429") ||
		strings.Contains(msg, "resource_exhausted") ||
		strings.Contains(msg, "quota") ||
		strings.Contains(msg, "capacity") {
		isRateLimit = true
		return
	}

	// Transient backend errors (5xx, unavailable, internal, timeout)
	if strings.Contains(msg, "500") ||
		strings.Contains(msg, "502") ||
		strings.Contains(msg, "503") ||
		strings.Contains(msg, "unavailable") ||
		strings.Contains(msg, "internal") ||
		strings.Contains(msg, "timeout") {
		isTransient = true
		return
	}

	// Default: treat other bard errors as transient for retry purposes
	isTransient = true
	return
}

func deriveTierName(capacity, capacityField int) string {
	switch {
	case capacityField == 13 && capacity >= 2:
		return "Ultra"
	case capacityField == 13 && capacity == 1:
		return "Pro+"
	case capacityField == 12 && capacity >= 3:
		return "Pro+"
	case capacityField == 12 && capacity == 2:
		return "Pro"
	default:
		return "Free"
	}
}
