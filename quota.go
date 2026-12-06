package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
)

type GeminiUsagePool struct {
	PoolType         string  `json:"poolType"`
	PercentageUsed   float64 `json:"percentageUsed"`
	RemainingCredits string  `json:"remainingCredits"`
	GXU              *struct {
		WindowRefreshesAt string `json:"windowRefreshesAt"`
	} `json:"gxu,omitempty"`
}

type GeminiUsageInfo struct {
	SubscriptionTier string            `json:"subscriptionTier"`
	Pools            []GeminiUsagePool `json:"pools"`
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

type quotaRequestRecord struct {
	At     time.Time
	Tokens int
}

type accountQuotaState struct {
	Requests         []quotaRequestRecord
	DowngradedUntil  map[string]time.Time
	RateLimitedUntil time.Time
	RateLimitedModel string
}

type quotaSnapshot struct {
	Tier             string            `json:"tier"`
	Policy           string            `json:"policy,omitempty"`
	Requests1h       int               `json:"requests_1h"`
	Requests24h      int               `json:"requests_24h"`
	Tokens24h        int               `json:"tokens_24h"`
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
	cutoff := now.Add(-24 * time.Hour)
	kept := state.Requests[:0]
	for _, r := range state.Requests {
		if r.At.After(cutoff) {
			kept = append(kept, r)
		}
	}
	state.Requests = kept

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

func recordQuotaSuccess(clientKey, requestedModel, actualModel string, tokens int) {
	now := time.Now().UTC()
	if tokens < 0 {
		tokens = 0
	}

	quotaTrackerMu.Lock()
	defer quotaTrackerMu.Unlock()

	state := getOrCreateQuotaStateLocked(clientKey)
	pruneQuotaStateLocked(state, now)
	state.Requests = append(state.Requests, quotaRequestRecord{
		At:     now,
		Tokens: tokens,
	})

	reqNorm := strings.TrimSpace(requestedModel)
	actNorm := strings.TrimSpace(actualModel)
	if reqNorm != "" && actNorm != "" &&
		!strings.EqualFold(reqNorm, geminiAutoModelID) &&
		!strings.EqualFold(reqNorm, actNorm) {
		state.DowngradedUntil[reqNorm] = now.Add(defaultRateLimitCooldown)
	}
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
		cutoff1h := now.Add(-1 * time.Hour)
		cutoff24h := now.Add(-24 * time.Hour)
		for _, r := range state.Requests {
			if r.At.After(cutoff24h) {
				snap.Requests24h++
				snap.Tokens24h += r.Tokens
				if r.At.After(cutoff1h) {
					snap.Requests1h++
				}
			}
		}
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
			Description:       fmt.Sprintf("Rate-Limited | Used 1h: %d req, 24h: %d req (~%d tokens)", snap.Requests1h, snap.Requests24h, snap.Tokens24h),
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
		statusDesc := fmt.Sprintf("%s | Used 1h: %d req, 24h: %d req (~%d tokens)",
			tierDesc, snap.Requests1h, snap.Requests24h, snap.Tokens24h)
		groups = append(groups, quotaGroup{
			DisplayName: "Gemini Web — Status",
			Buckets: []quotaBucket{
				{
					Window:            "Status",
					RemainingFraction: 1.0,
					Description:       statusDesc,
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
