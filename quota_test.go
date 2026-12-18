package main

import (
	"encoding/json"
	"testing"
	"time"
)

func TestNormalizeModelName(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"4 Neon High", "gemini-4-neon"},
		{"4 Neon Low", "gemini-4-neon"},
		{"4 Neon Medium", "gemini-4-neon"},
		{"4 Neon", "gemini-4-neon"},
		{"4 Hydrogen", "gemini-4-hydrogen"},
		{"4 Carbon", "gemini-4-carbon"},
		{"3.5 Flash-Lite", "gemini-3.5-flash-lite"},
		{"2.5 Pro", "gemini-2.5-pro"},
		{"gemini-4-neon", "gemini-4-neon"},
		{"gemini-4-hydrogen", "gemini-4-hydrogen"},
		{"Gemini 4 Neon", "gemini-4-neon"},
		{"", ""},
		{"  4 Neon High  ", "gemini-4-neon"},
	}

	for _, tt := range tests {
		result := normalizeModelName(tt.input)
		if result != tt.expected {
			t.Errorf("normalizeModelName(%q) = %q, want %q", tt.input, result, tt.expected)
		}
	}
}

// TestParseGeminiUsageRPCWithCredits tests parsing of live jSf9Qc RPC payload with credits.
func TestParseGeminiUsageRPCWithCredits(t *testing.T) {
	// Live payload from Gemini Web (inner JSON)
	innerPayload := `[2, [[2390, 0.01, 1, [[1796694673, 661498000]], null, null, 2400], [48366, 0.00036069, 2, [[1797231073, 661555000]], null, null, 48384]], false]`

	// Wrap in batchexecute envelope: )]}'\n[["wrb.fr","jSf9Qc",<inner_json>,null,null,null,"generic"]]
	innerJSON, _ := json.Marshal(innerPayload)
	envelope := `)]}'
[["wrb.fr","jSf9Qc",` + string(innerJSON) + `,null,null,null,"generic"]]`

	info, ok := parseGeminiUsageRPC([]byte(envelope))
	if !ok {
		t.Fatal("parseGeminiUsageRPC returned false")
	}

	if info.SubscriptionTier != "Pro" {
		t.Errorf("SubscriptionTier = %q, want \"Pro\"", info.SubscriptionTier)
	}

	if len(info.Pools) != 2 {
		t.Errorf("len(Pools) = %d, want 2", len(info.Pools))
	}

	if info.Pools[0].RemainingCredits != "2390/2400" {
		t.Errorf("Pools[0].RemainingCredits = %q, want \"2390/2400\"", info.Pools[0].RemainingCredits)
	}
	if info.Pools[0].TotalCredits != "2400" {
		t.Errorf("Pools[0].TotalCredits = %q, want \"2400\"", info.Pools[0].TotalCredits)
	}

	if info.Pools[1].RemainingCredits != "48366/48384" {
		t.Errorf("Pools[1].RemainingCredits = %q, want \"48366/48384\"", info.Pools[1].RemainingCredits)
	}
	if info.Pools[1].TotalCredits != "48384" {
		t.Errorf("Pools[1].TotalCredits = %q, want \"48384\"", info.Pools[1].TotalCredits)
	}

	if info.Throttled != false {
		t.Errorf("Throttled = %v, want false", info.Throttled)
	}

	// Test throttled = true case
	throttledInnerPayload := `[2, [[2390, 0.01, 1, [[1796694673, 661498000]], null, null, 2400], [48366, 0.00036069, 2, [[1797231073, 661555000]], null, null, 48384]], true]`
	throttledInnerJSON, _ := json.Marshal(throttledInnerPayload)
	throttledEnvelope := `)]}'
[["wrb.fr","jSf9Qc",` + string(throttledInnerJSON) + `,null,null,null,"generic"]]`
	info2, ok2 := parseGeminiUsageRPC([]byte(throttledEnvelope))
	if !ok2 {
		t.Fatal("parseGeminiUsageRPC returned false for throttled payload")
	}
	if info2.Throttled != true {
		t.Errorf("Throttled = %v, want true", info2.Throttled)
	}
}

func TestRecordQuotaSuccessDowngradeDetection(t *testing.T) {
	// Reset quota tracker
	quotaTrackerMu.Lock()
	quotaTracker = make(map[string]*accountQuotaState)
	quotaTrackerMu.Unlock()

	clientKey := "test-client"

	// Test 1: "4 Neon High" should NOT trigger downgrade for "gemini-4-neon"
	recordQuotaSuccess(clientKey, "gemini-4-neon", "4 Neon High", 0)

	quotaTrackerMu.RLock()
	state := quotaTracker[clientKey]
	quotaTrackerMu.RUnlock()

	if state != nil && len(state.DowngradedUntil) > 0 {
		t.Errorf("Expected no downgrade for '4 Neon High' when requested 'gemini-4-neon', got: %v", state.DowngradedUntil)
	}

	// Reset
	quotaTrackerMu.Lock()
	quotaTracker = make(map[string]*accountQuotaState)
	quotaTrackerMu.Unlock()

	// Test 2: "3.5 Flash-Lite" SHOULD trigger downgrade for "gemini-4-carbon"
	recordQuotaSuccess(clientKey, "gemini-4-carbon", "3.5 Flash-Lite", 0)

	quotaTrackerMu.RLock()
	state = quotaTracker[clientKey]
	quotaTrackerMu.RUnlock()

	if state == nil || len(state.DowngradedUntil) == 0 {
		t.Error("Expected downgrade for '3.5 Flash-Lite' when requested 'gemini-4-carbon', but got none")
	} else {
		found := false
		for model, until := range state.DowngradedUntil {
			if model == "gemini-4-carbon" && until.After(time.Now().UTC()) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("Expected downgrade entry for 'gemini-4-carbon', got: %v", state.DowngradedUntil)
		}
	}

	// Reset
	quotaTrackerMu.Lock()
	quotaTracker = make(map[string]*accountQuotaState)
	quotaTrackerMu.Unlock()

	// Test 3: Same model (case insensitive) should not trigger downgrade
	recordQuotaSuccess(clientKey, "gemini-4-neon", "GEMINI-4-NEON", 0)

	quotaTrackerMu.RLock()
	state = quotaTracker[clientKey]
	quotaTrackerMu.RUnlock()

	if state != nil && len(state.DowngradedUntil) > 0 {
		t.Errorf("Expected no downgrade for same model (case diff), got: %v", state.DowngradedUntil)
	}

	// Reset
	quotaTrackerMu.Lock()
	quotaTracker = make(map[string]*accountQuotaState)
	quotaTrackerMu.Unlock()

	// Test 4: gemini-auto should not trigger downgrade
	recordQuotaSuccess(clientKey, "gemini-auto", "4 Neon High", 0)

	quotaTrackerMu.RLock()
	state = quotaTracker[clientKey]
	quotaTrackerMu.RUnlock()

	if state != nil && len(state.DowngradedUntil) > 0 {
		t.Errorf("Expected no downgrade for gemini-auto, got: %v", state.DowngradedUntil)
	}
}
