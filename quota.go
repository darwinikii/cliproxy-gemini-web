package main

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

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

func buildQuotaForClient(clientKey string, client *Client) quotaFetchResponse {
	anonymous := client != nil && client.anonymous
	snap := getQuotaSnapshot(clientKey, client, anonymous)

	tierDesc := fmt.Sprintf("Tier: %s", snap.Tier)
	if snap.Policy != "" {
		tierDesc += fmt.Sprintf(" (%s)", snap.Policy)
	}
	sessionDesc := fmt.Sprintf("%s | Used 1h: %d req, 24h: %d req (~%d tokens)",
		tierDesc, snap.Requests1h, snap.Requests24h, snap.Tokens24h)

	sessionBucket := quotaBucket{
		Window:            "Healthy",
		RemainingFraction: 1.0,
		Description:       sessionDesc,
	}
	if snap.RateLimited {
		sessionBucket.Window = "Rate-Limited"
		sessionBucket.RemainingFraction = 0.0
		sessionBucket.ResetTime = snap.RateLimitedUntil
	} else if client != nil && !client.anonymous && !client.IsHealthy() {
		sessionBucket.Window = "Unhealthy"
		sessionBucket.RemainingFraction = 0.0
	}

	var modelIDs []string
	if anonymous {
		modelIDs = anonymousModelIDs()
	} else if client != nil {
		modelIDs = clientModelIDs(client)
	}

	modelBuckets := make([]quotaBucket, 0, len(modelIDs))
	for _, id := range modelIDs {
		bucket := quotaBucket{
			Window:            id,
			RemainingFraction: 1.0,
			Description:       fmt.Sprintf("%s — Available", id),
		}
		if snap.RateLimited {
			bucket.RemainingFraction = 0.0
			bucket.ResetTime = snap.RateLimitedUntil
			bucket.Description = fmt.Sprintf("%s — Rate-limited", id)
		} else if resetAt, ok := snap.DowngradedModels[id]; ok {
			bucket.RemainingFraction = 0.0
			bucket.ResetTime = resetAt
			bucket.Description = fmt.Sprintf("%s — Downgraded (quota exhausted)", id)
		}
		modelBuckets = append(modelBuckets, bucket)
	}

	groups := []quotaGroup{
		{
			DisplayName: "Gemini Web — Account Tier & Session",
			Buckets:     []quotaBucket{sessionBucket},
		},
	}
	if len(modelBuckets) > 0 {
		groups = append(groups, quotaGroup{
			DisplayName: "Gemini Web — Models",
			Buckets:     modelBuckets,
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
