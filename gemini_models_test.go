package main

import (
	"encoding/json"
	"testing"
)

func TestAnonymousModels(t *testing.T) {
	if len(anonymousModels) != 5 {
		t.Fatalf("len(anonymousModels) = %d, want 5", len(anonymousModels))
	}

	tests := []struct {
		name         string
		modelName    string
		defaultModel string
		wantName     string
		wantMode     int
		wantThink    int
		wantErr      bool
	}{
		{
			name:         "gemini-auto",
			modelName:    "gemini-auto",
			defaultModel: "gemini-auto",
			wantName:     "gemini-auto",
			wantMode:     4,
			wantThink:    4,
		},
		{
			name:         "gemini-4-hydrogen",
			modelName:    "gemini-4-hydrogen",
			defaultModel: "gemini-auto",
			wantName:     "gemini-4-hydrogen",
			wantMode:     1,
			wantThink:    4,
		},
		{
			name:         "gemini-4-neon",
			modelName:    "gemini-4-neon",
			defaultModel: "gemini-auto",
			wantName:     "gemini-4-neon",
			wantMode:     2,
			wantThink:    0,
		},
		{
			name:         "gemini-4-carbon",
			modelName:    "gemini-4-carbon",
			defaultModel: "gemini-auto",
			wantName:     "gemini-4-carbon",
			wantMode:     3,
			wantThink:    4,
		},
		{
			name:         "gemini-flash-lite",
			modelName:    "gemini-flash-lite",
			defaultModel: "gemini-auto",
			wantName:     "gemini-flash-lite",
			wantMode:     6,
			wantThink:    4,
		},
		{
			name:         "legacy alias gemini-3.7-flash",
			modelName:    "gemini-3.7-flash",
			defaultModel: "gemini-auto",
			wantName:     "gemini-4-hydrogen",
			wantMode:     1,
			wantThink:    4,
		},
		{
			name:         "legacy alias gemini-3.6-flash",
			modelName:    "gemini-3.6-flash",
			defaultModel: "gemini-auto",
			wantName:     "gemini-4-hydrogen",
			wantMode:     1,
			wantThink:    4,
		},
		{
			name:         "legacy alias gemini-3.5-flash",
			modelName:    "gemini-3.5-flash",
			defaultModel: "gemini-auto",
			wantName:     "gemini-4-hydrogen",
			wantMode:     1,
			wantThink:    4,
		},
		{
			name:         "legacy alias gemini-3.5-flash-thinking",
			modelName:    "gemini-3.5-flash-thinking",
			defaultModel: "gemini-auto",
			wantName:     "gemini-4-neon",
			wantMode:     2,
			wantThink:    0,
		},
		{
			name:         "legacy alias gemini-3.5-flash-thinking-lite",
			modelName:    "gemini-3.5-flash-thinking-lite",
			defaultModel: "gemini-auto",
			wantName:     "gemini-4-neon",
			wantMode:     2,
			wantThink:    0,
		},
		{
			name:         "legacy alias gemini-3.1-pro",
			modelName:    "gemini-3.1-pro",
			defaultModel: "gemini-auto",
			wantName:     "gemini-4-carbon",
			wantMode:     3,
			wantThink:    4,
		},
		{
			name:         "legacy alias gemini-3.1-pro-enhanced",
			modelName:    "gemini-3.1-pro-enhanced",
			defaultModel: "gemini-auto",
			wantName:     "gemini-4-carbon",
			wantMode:     3,
			wantThink:    4,
		},
		{
			name:         "unknown model falls back to default alias",
			modelName:    "unknown-model",
			defaultModel: "gemini-3.6-flash",
			wantName:     "gemini-4-hydrogen",
			wantMode:     1,
			wantThink:    4,
		},
		{
			name:         "think override @think=1",
			modelName:    "gemini-4-hydrogen@think=1",
			defaultModel: "gemini-auto",
			wantName:     "gemini-4-hydrogen",
			wantMode:     1,
			wantThink:    1,
		},
		{
			name:         "think override @think=2",
			modelName:    "gemini-auto@think=2",
			defaultModel: "gemini-auto",
			wantName:     "gemini-auto",
			wantMode:     4,
			wantThink:    2,
		},
		{
			name:         "gemini-web prefix stripped",
			modelName:    "gemini-web/gemini-4-hydrogen",
			defaultModel: "gemini-auto",
			wantName:     "gemini-4-hydrogen",
			wantMode:     1,
			wantThink:    4,
		},
		{
			name:         "colon suffix :high",
			modelName:    "gemini-3.5-flash:high",
			defaultModel: "gemini-auto",
			wantName:     "gemini-4-hydrogen",
			wantMode:     1,
			wantThink:    2,
		},
		{
			name:         "paren suffix (medium)",
			modelName:    "gemini-auto(medium)",
			defaultModel: "gemini-auto",
			wantName:     "gemini-auto",
			wantMode:     4,
			wantThink:    4,
		},
		{
			name:         "invalid think override falls back",
			modelName:    "gemini-4-hydrogen@think=invalid",
			defaultModel: "gemini-auto",
			wantName:     "gemini-4-hydrogen",
			wantMode:     1,
			wantThink:    4,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			name, mode, think, extra, err := resolveAnonymousModel(tt.modelName, tt.defaultModel)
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
			if name != tt.wantName {
				t.Errorf("name = %q, want %q", name, tt.wantName)
			}
			if mode != tt.wantMode {
				t.Errorf("mode = %d, want %d", mode, tt.wantMode)
			}
			if think != tt.wantThink {
				t.Errorf("think = %d, want %d", think, tt.wantThink)
			}
			_ = extra
		})
	}
}

func TestThinkingLevelMapping(t *testing.T) {
	tests := []struct {
		effort   string
		expected int
	}{
		{"low", 1},
		{"minimal", 1},
		{"none", 1},
		{"medium", 4},
		{"med", 4},
		{"high", 2},
		{"xhigh", 2},
		{"max", 2},
		{"", 4},
		{"invalid", 4},
	}

	for _, tt := range tests {
		result := thinkingLevelFromEffort(tt.effort)
		if result != tt.expected {
			t.Errorf("thinkingLevelFromEffort(%q) = %d, want %d", tt.effort, result, tt.expected)
		}
	}
}

func TestThinkingLevelToString(t *testing.T) {
	tests := []struct {
		level    int
		expected string
	}{
		{1, "low"},
		{2, "high"},
		{4, "medium"},
		{0, "medium"},
		{3, "medium"},
	}

	for _, tt := range tests {
		result := thinkingLevelToString(tt.level)
		if result != tt.expected {
			t.Errorf("thinkingLevelToString(%d) = %q, want %q", tt.level, result, tt.expected)
		}
	}
}

func TestGeminiModelNames(t *testing.T) {
	name, aliases := geminiModelNames("gemini-1.5-pro", "Pro", "Gemini 1.5 Pro")
	if name == "" {
		t.Error("name should not be empty")
	}
	if len(aliases) == 0 {
		t.Error("aliases should not be empty")
	}
	found := false
	for _, a := range aliases {
		if a == "gemini-1.5-pro" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("model ID not in aliases: %v", aliases)
	}
}

func TestResolveGeminiModel(t *testing.T) {
	models := []geminiModel{
		{
			ModelInfo:   ModelInfo{ID: "gemini-1.5-pro", DisplayName: "Gemini 1.5 Pro"},
			ModelID:     "gemini-1.5-pro",
			ModelNumber: 3,
			Aliases:     []string{"gemini-1.5-pro", "gemini-pro"},
		},
		{
			ModelInfo:   ModelInfo{ID: "gemini-1.5-flash", DisplayName: "Gemini 1.5 Flash"},
			ModelID:     "gemini-1.5-flash",
			ModelNumber: 1,
			Aliases:     []string{"gemini-1.5-flash", "gemini-flash"},
		},
		{
			ModelInfo:   ModelInfo{ID: "gemini-auto", DisplayName: "Auto"},
			ModelID:     "gemini-auto",
			ModelNumber: 4,
			Aliases:     []string{"gemini-auto"},
		},
	}

	tests := []struct {
		name      string
		requested string
		wantID    string
		wantErr   bool
	}{
		{"exact match", "gemini-1.5-pro", "gemini-1.5-pro", false},
		{"alias match", "gemini-pro", "gemini-1.5-pro", false},
		{"case insensitive", "GEMINI-1.5-FLASH", "gemini-1.5-flash", false},
		{"auto model", "gemini-auto", "gemini-auto", false},
		{"empty defaults to first", "", "gemini-1.5-pro", false},
		{"unknown model", "unknown", "", true},
		{"gemini-advanced maps to pro", "gemini-advanced", "gemini-1.5-pro", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			model, err := resolveGeminiModel(tt.requested, models)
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
			if model.ID != tt.wantID {
				t.Errorf("model.ID = %q, want %q", model.ID, tt.wantID)
			}
		})
	}
}

func TestParseGeminiModelsReport(t *testing.T) {
	mockResponse := `)]}'
[
  ["wrb.fr", "otAQ7b", "[[1,2,3]]", "generic"]
]
`
	_, _, err := parseGeminiModelsReport([]byte(mockResponse))
	if err == nil {
		t.Error("expected error for mock response without valid data")
	}
}

func TestParseGeminiModelsReportDisplayFields(t *testing.T) {
	makeEntry := func(id, category, subtitle, modelName string, modelNum int) []any {
		entry := make([]any, 20)
		entry[0] = id
		entry[1] = category
		entry[11] = subtitle
		entry[12] = modelName
		entry[17] = modelNum
		entry[19] = modelName
		return entry
	}

	status := make([]any, 25)
	status[14] = 1000
	neonEntry := makeEntry("m_neon", "Thinking", "Deeper analysis", "4 Neon", 3)
	neonEntry[7] = true
	neonEntry[8] = "Neon4p0"
	neonEntry[9] = 4
	status[15] = []any{
		makeEntry("m_hydrogen", "Fast", "Everyday help", "4 Hydrogen", 1),
		neonEntry,
		makeEntry("m_carbon", "Pro", "Code & complex work", "4 Carbon", 3),
	}
	status[16] = []any{8}
	status[24] = []any{"neon_pro_policy"}
	statusJSON, err := json.Marshal(status)
	if err != nil {
		t.Fatalf("marshal status: %v", err)
	}
	envelope := [][]any{
		{"wrb.fr", "otAQ7b", string(statusJSON), "generic"},
	}
	envelopeJSON, err := json.Marshal(envelope)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}

	body := append([]byte(")]}'\n"), envelopeJSON...)
	models, skipped, accountMeta, err := parseGeminiModelsReportWithMeta(body)
	if err != nil {
		t.Fatalf("parseGeminiModelsReportWithMeta error: %v", err)
	}
	if accountMeta.TierName != "Pro" {
		t.Errorf("accountMeta.TierName = %q, want %q", accountMeta.TierName, "Pro")
	}
	if accountMeta.Policy != "neon_pro_policy" {
		t.Errorf("accountMeta.Policy = %q, want %q", accountMeta.Policy, "neon_pro_policy")
	}
	if len(skipped) != 0 {
		t.Errorf("unexpected skipped entries: %v", skipped)
	}
	if len(models) != 3 {
		t.Fatalf("len(models) = %d, want 3", len(models))
	}

	want := []struct {
		id          string
		displayName string
		description string
		modelNumber int
	}{
		{"gemini-4-hydrogen", "4 Hydrogen", "Everyday help", 1},
		{"gemini-4-neon", "4 Neon", "Deeper analysis", 4},
		{"gemini-4-carbon", "4 Carbon", "Code & complex work", 3},
	}
	for i, w := range want {
		if models[i].ID != w.id {
			t.Errorf("models[%d].ID = %q, want %q", i, models[i].ID, w.id)
		}
		if models[i].DisplayName != w.displayName {
			t.Errorf("models[%d].DisplayName = %q, want %q", i, models[i].DisplayName, w.displayName)
		}
		if models[i].Description != w.description {
			t.Errorf("models[%d].Description = %q, want %q", i, models[i].Description, w.description)
		}
		if models[i].ModelNumber != w.modelNumber {
			t.Errorf("models[%d].ModelNumber = %d, want %d", i, models[i].ModelNumber, w.modelNumber)
		}
	}
}

func TestGeminiAccountCapacity(t *testing.T) {
	tests := []struct {
		name         string
		tiers        []any
		capabilities []any
		wantCap      int
		wantField    int
	}{
		{"tier 21", []any{21}, nil, 1, 13},
		{"tier 22", []any{22}, nil, 2, 13},
		{"capability 115", nil, []any{115}, 4, 12},
		{"tier 16", []any{16}, nil, 3, 12},
		{"capability 106", nil, []any{106}, 3, 12},
		{"tier 8", []any{8}, nil, 2, 12},
		{"capability 19", nil, []any{19}, 2, 12},
		{"default", []any{1}, []any{1}, 1, 12},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cap, field := geminiAccountCapacity(tt.tiers, tt.capabilities)
			if cap != tt.wantCap {
				t.Errorf("capacity = %d, want %d", cap, tt.wantCap)
			}
			if field != tt.wantField {
				t.Errorf("capacityField = %d, want %d", field, tt.wantField)
			}
		})
	}
}

func TestModelInfoJSONSerialization(t *testing.T) {
	model := ModelInfo{
		ID:                         "gemini-web/gemini-3.5-flash",
		Object:                     "model",
		OwnedBy:                    "google",
		DisplayName:                "Gemini 3.5 Flash",
		Name:                       "gemini-3.5-flash",
		Description:                "Fast and versatile model",
		SupportedGenerationMethods: []string{"chat-completions"},
		UserDefined:                false,
		Thinking: struct {
			Levels []string `json:"Levels"`
		}{Levels: []string{"low", "medium", "high"}},
	}

	data, err := json.Marshal(model)
	if err != nil {
		t.Fatalf("failed to marshal: %v", err)
	}

	var parsed ModelInfo
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("failed to unmarshal: %v", err)
	}

	if parsed.ID != model.ID {
		t.Errorf("ID mismatch: %s != %s", parsed.ID, model.ID)
	}
	if len(parsed.Thinking.Levels) != 3 {
		t.Errorf("Thinking.Levels length mismatch: %d", len(parsed.Thinking.Levels))
	}
}
