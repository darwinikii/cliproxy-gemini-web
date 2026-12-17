package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const (
	geminiUserStatusRPC  = "otAQ7b"
	geminiModelHeaderKey = "x-goog-ext-525001261-jspb"
	maxModelResponseSize = 8 << 20
	geminiAutoModelID    = "gemini-auto"
)

var (
	accessTokenRegex         = regexp.MustCompile(`"SNlM0e":"([^"]+)"`)
	accessTokenFallbackRegex = regexp.MustCompile(`\["SNlM0e","([^"]+)"\]`)
	pushIDRegex              = regexp.MustCompile(`"qKIAYe":"([^"]+)"`)
	buildLabelRegex          = regexp.MustCompile(`"cfb2h":"([^"]+)"`)
	sessionIDRegex           = regexp.MustCompile(`"FdrFJe":"([^"]+)"`)
	languageRegex            = regexp.MustCompile(`"TuX5cc":"([^"]+)"`)
)

type ModelSelectionError struct {
	Message     string
	Unavailable bool
}

func (e *ModelSelectionError) Error() string { return e.Message }

type geminiModel struct {
	ModelInfo
	ModelID       string
	Capacity      int
	CapacityField int
	ModelNumber   int
	Aliases       []string
	// Browser header fields
	Language   string
	BuildLabel string
	Timezone   string
}

type ModelInfo struct {
	ID                         string   `json:"ID"`
	Object                     string   `json:"Object"`
	OwnedBy                    string   `json:"OwnedBy"`
	DisplayName                string   `json:"DisplayName"`
	Name                       string   `json:"Name"`
	Description                string   `json:"Description"`
	SupportedGenerationMethods []string `json:"SupportedGenerationMethods"`
	UserDefined                bool     `json:"UserDefined"`
	Thinking                   struct {
		Levels []string `json:"Levels"`
	} `json:"Thinking"`
}

type geminiAccountMeta struct {
	TierName      string
	Policy        string
	Capacity      int
	CapacityField int
}

var anonymousModels = map[string]struct {
	Mode  int
	Think int
	Desc  string
	Extra map[int]int
}{
	// Mode numbers from otAQ7b GetUserStatus field[17] (ground truth):
	// Auto=6, Hydrogen=1, Neon=3, Carbon=3
	"gemini-auto":       {Mode: 6, Think: 4, Desc: "Auto model selection", Extra: map[int]int{}},
	"gemini-4-hydrogen": {Mode: 1, Think: 4, Desc: "Fast model (Gemini 4 Hydrogen)", Extra: map[int]int{}},
	"gemini-4-neon":     {Mode: 3, Think: 0, Desc: "Thinking model (Gemini 4 Neon)", Extra: map[int]int{}},
	"gemini-4-carbon":   {Mode: 3, Think: 4, Desc: "Pro model (Gemini 4 Carbon; requires cookie for real routing)", Extra: map[int]int{79: 3}},
	"gemini-flash-lite": {Mode: 6, Think: 4, Desc: "Lightweight fast model", Extra: map[int]int{}},
}

var advertisedAnonymousModels = []string{geminiAutoModelID}

var anonymousModelAliases = map[string]string{
	"gemini-3.7-flash":               "gemini-4-hydrogen",
	"gemini-3.6-flash":               "gemini-4-hydrogen",
	"gemini-3.5-flash":               "gemini-4-hydrogen",
	"gemini-3.5-flash-thinking":      "gemini-4-neon",
	"gemini-3.5-flash-thinking-lite": "gemini-4-neon",
	"gemini-3.1-pro":                 "gemini-4-carbon",
	"gemini-3.1-pro-enhanced":        "gemini-4-carbon",
}

var (
	geminiVersionPattern = regexp.MustCompile(`\b(\d+)(?:\.\d+)?\b`)
	geminiSlugSeparator  = regexp.MustCompile(`[^a-z0-9.]+`)
)

func fetchGeminiModels(ctx context.Context, client *http.Client, token, cookieHeader, buildLabel, sessionID, language, generationID, authUser, baseBatchExecURL string) ([]geminiModel, []string, error) {
	models, skipped, _, err := fetchGeminiModelsWithMeta(ctx, client, token, cookieHeader, buildLabel, sessionID, language, generationID, authUser, baseBatchExecURL)
	return models, skipped, err
}

func fetchGeminiModelsWithMeta(ctx context.Context, client *http.Client, token, cookieHeader, buildLabel, sessionID, language, generationID, authUser, baseBatchExecURL string) ([]geminiModel, []string, geminiAccountMeta, error) {
	return fetchGeminiModelsRequest(ctx, client, token, cookieHeader, buildLabel, sessionID, language, generationID, authUser, baseBatchExecURL, false)
}

func fetchAnonymousGeminiModels(ctx context.Context, client *http.Client, buildLabel, sessionID, language, generationID, baseBatchExecURL string) ([]geminiModel, []string, geminiAccountMeta, error) {
	return fetchGeminiModelsRequest(ctx, client, "", "", buildLabel, sessionID, language, generationID, "", baseBatchExecURL, true)
}

func fetchGeminiModelsRequest(ctx context.Context, client *http.Client, token, cookieHeader, buildLabel, sessionID, language, generationID, authUser, baseBatchExecURL string, allowAnonymous bool) ([]geminiModel, []string, geminiAccountMeta, error) {
	if client == nil {
		return nil, nil, geminiAccountMeta{}, errors.New("Gemini model discovery requires an HTTP client")
	}
	if !allowAnonymous && (token == "" || cookieHeader == "") {
		return nil, nil, geminiAccountMeta{}, errors.New("Gemini model discovery requires an authenticated session")
	}
	if language == "" {
		language = "en"
	}
	if baseBatchExecURL == "" {
		baseBatchExecURL = EndpointBatchExec
	}
	query := url.Values{
		"rpcids":      {geminiUserStatusRPC},
		"hl":          {language},
		"_reqid":      {strconv.Itoa(rand.Intn(90000) + 10000)},
		"rt":          {"c"},
		"source-path": {geminiSourcePath(authUser)},
	}
	if buildLabel != "" {
		query.Set("bl", buildLabel)
	}
	if sessionID != "" {
		query.Set("f.sid", sessionID)
	}
	form := url.Values{
		"f.req": {`[[["otAQ7b","[]",null,"generic"]]]`},
	}
	if token != "" {
		form.Set("at", token)
	}
	endpoint := geminiAccountURL(baseBatchExecURL, authUser) + "?" + query.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, nil, geminiAccountMeta{}, fmt.Errorf("create Gemini model discovery request: %w", err)
	}
	for name, value := range DefaultHeaders {
		request.Header.Set(name, value)
	}
	if cookieHeader != "" {
		request.Header.Set("Cookie", cookieHeader)
	}
	batchHeader := make([]any, 17)
	batchHeader[0] = 1
	batchHeader[8] = []int{4, 5, 6, 8}
	batchHeader[16] = generationID
	headerJSON, _ := json.Marshal(batchHeader)
	request.Header.Set(geminiModelHeaderKey, string(headerJSON))
	request.Header.Set("x-goog-ext-73010989-jspb", "[0]")
	response, err := client.Do(request)
	if err != nil {
		var requestErr *url.Error
		if errors.As(err, &requestErr) {
			err = requestErr.Err
		}
		return nil, nil, geminiAccountMeta{}, fmt.Errorf("Gemini model discovery request failed: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, nil, geminiAccountMeta{}, fmt.Errorf("Gemini model discovery failed with HTTP status %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxModelResponseSize+1))
	if err != nil {
		return nil, nil, geminiAccountMeta{}, fmt.Errorf("read Gemini model discovery response: %w", err)
	}
	if len(body) > maxModelResponseSize {
		return nil, nil, geminiAccountMeta{}, errors.New("Gemini model discovery response is too large")
	}
	return parseGeminiModelsReportWithMeta(body, language, buildLabel)
}

func parseGeminiModelsReport(body []byte) ([]geminiModel, []string, error) {
	models, skipped, _, err := parseGeminiModelsReportWithMeta(body, "en", "")
	return models, skipped, err
}

func parseGeminiModelsReportWithMeta(body []byte, language, buildLabel string) ([]geminiModel, []string, geminiAccountMeta, error) {
	body = bytes.TrimSpace(body)
	body = bytes.TrimPrefix(body, []byte(")]}'"))
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var records [][]any
	for {
		var value any
		if err := decoder.Decode(&value); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, nil, geminiAccountMeta{}, errors.New("invalid Gemini model discovery response")
		}
		collectGeminiModelRecords(value, &records)
	}
	var models []geminiModel
	var skipped []string
	var accountMeta geminiAccountMeta
	skip := func(reason string, entry any) {
		raw, _ := json.Marshal(entry)
		if len(raw) > 300 {
			raw = append(raw[:300], "..."...)
		}
		skipped = append(skipped, reason+": "+string(raw))
	}
	seen := make(map[string]bool)
	publicNames := make(map[string]bool)
	for _, record := range records {
		if reject, ok := geminiArrayValue(record, 5).([]any); ok {
			if code, ok := geminiInteger(geminiArrayValue(reject, 0)); ok && code != 0 {
				return nil, nil, geminiAccountMeta{}, fmt.Errorf("Gemini model discovery RPC rejected the session (code %d)", code)
			}
		}
		var status []any
		switch value := geminiArrayValue(record, 2).(type) {
		case string:
			bodyDecoder := json.NewDecoder(strings.NewReader(value))
			bodyDecoder.UseNumber()
			if err := bodyDecoder.Decode(&status); err != nil {
				return nil, nil, geminiAccountMeta{}, errors.New("invalid Gemini user status response")
			}
		case []any:
			status = value
		default:
			return nil, nil, geminiAccountMeta{}, errors.New("Gemini model discovery returned no user status")
		}
		if rawStatus := geminiArrayValue(status, 14); rawStatus != nil {
			code, ok := geminiInteger(rawStatus)
			if !ok {
				return nil, nil, geminiAccountMeta{}, errors.New("invalid Gemini account status")
			}
			if code != 1000 {
				return nil, nil, geminiAccountMeta{}, fmt.Errorf("Gemini account cannot select models (status %d); verify access and cookies on Gemini Web", code)
			}
		}
		capacity, capacityField := geminiAccountCapacity(geminiArrayValue(status, 16), geminiArrayValue(status, 17))
		accountMeta.Capacity = capacity
		accountMeta.CapacityField = capacityField
		accountMeta.TierName = deriveTierName(capacity, capacityField)
		if policyArr, ok := geminiArrayValue(status, 24).([]any); ok {
			if policy := geminiFirstString(policyArr, 0); policy != "" {
				accountMeta.Policy = policy
			}
		}
		entries, _ := geminiArrayValue(status, 15).([]any)
		for _, entry := range entries {
			fields, ok := entry.([]any)
			if !ok {
				skip("entry is not a list", entry)
				continue
			}
			modelID := geminiFirstString(fields, 0)
			if modelID == "" {
				skip("entry has no model ID", entry)
				continue
			}
			if seen[modelID] {
				skip("duplicate model ID", entry)
				continue
			}
			category := geminiFirstString(fields, 1, 10)
			display := geminiFirstString(fields, 19, 12, 11, 2, 1)
			description := geminiFirstString(fields, 11, 12, 2, 19)
			name, aliases := geminiModelNames(modelID, category, display)
			if publicNames[name] {
				suffix := modelID
				if len(suffix) > 8 {
					suffix = suffix[:8]
				}
				name += "-" + strings.ToLower(suffix)
			}
			rawNumber := geminiArrayValue(fields, 17)
			if rawNumber == nil {
				rawNumber = geminiArrayValue(fields, 9)
			}
			modelNumber := 1
			if rawNumber != nil {
				var valid bool
				modelNumber, valid = geminiInteger(rawNumber)
				if !valid || modelNumber <= 0 {
					skip("invalid model number", entry)
					continue
				}
			}
			thinkingLevels := extractPolicyThinkingLevels(status, modelID)
			if name == geminiAutoModelID {
				thinkingLevels = nil
			}
			models = append(models, geminiModel{
				ModelInfo: ModelInfo{
					ID:                         name,
					Object:                     "model",
					OwnedBy:                    "google",
					DisplayName:                display,
					Name:                       name,
					Description:                description,
					SupportedGenerationMethods: []string{"chat-completions"},
					UserDefined:                false,
					Thinking: struct {
						Levels []string `json:"Levels"`
					}{Levels: thinkingLevels},
				},
				ModelID:       modelID,
				Capacity:      capacity,
				CapacityField: capacityField,
				ModelNumber:   modelNumber,
				Aliases:       aliases,
				Language:      language,
				BuildLabel:    buildLabel,
				Timezone:      "Europe/Istanbul", // default from browser capture
			})
			seen[modelID] = true
			publicNames[name] = true
		}
	}
	if len(models) == 0 {
		if len(skipped) > 0 {
			return nil, skipped, accountMeta, fmt.Errorf("Gemini model discovery returned no usable models; skipped %s", strings.Join(skipped, "; "))
		}
		return nil, nil, accountMeta, errors.New("Gemini model discovery returned no available models")
	}
	return models, skipped, accountMeta, nil
}

func collectGeminiModelRecords(value any, records *[][]any) {
	items, ok := value.([]any)
	if !ok {
		return
	}
	if len(items) >= 2 {
		marker, _ := items[0].(string)
		rpcID, _ := items[1].(string)
		if marker == "wrb.fr" || marker == "er" {
			if rpcID == geminiUserStatusRPC {
				*records = append(*records, items)
			}
			return
		}
	}
	for _, item := range items {
		collectGeminiModelRecords(item, records)
	}
}

func geminiAccountCapacity(tierValue, capabilityValue any) (int, int) {
	tiers, _ := tierValue.([]any)
	capabilities, _ := capabilityValue.([]any)
	has := func(flags []any, want int) bool {
		for _, flag := range flags {
			if number, ok := geminiInteger(flag); ok && number == want {
				return true
			}
		}
		return false
	}
	switch {
	case has(tiers, 21):
		return 1, 13
	case has(tiers, 22):
		return 2, 13
	case has(capabilities, 115):
		return 4, 12
	case has(tiers, 16) || has(capabilities, 106):
		return 3, 12
	case has(tiers, 8) || has(capabilities, 19):
		return 2, 12
	default:
		return 1, 12
	}
}

func geminiModelNames(modelID, category, display string) (string, []string) {
	aliases := make(map[string]bool)
	add := func(value string) {
		if value = strings.ToLower(strings.TrimSpace(value)); value != "" {
			aliases[value] = true
		}
	}
	slug := func(value string) string {
		value = geminiSlugSeparator.ReplaceAllString(strings.ToLower(strings.TrimSpace(value)), "-")
		return strings.Trim(value, "-")
	}
	prefix := func(value string) string {
		if strings.HasPrefix(value, "gemini-") {
			return value
		}
		return "gemini-" + value
	}
	add(modelID)
	for _, value := range []string{category, display} {
		if value == "" {
			continue
		}
		add(value)
		add(slug(value))
		add(prefix(strings.TrimPrefix(slug(value), "gemini-")))
	}
	if category != "" {
		if version := geminiVersionPattern.FindStringSubmatch(display); len(version) > 1 {
			add("gemini-" + version[0] + "-" + slug(category))
			add("gemini-" + version[1] + "-" + slug(category))
		}
	}
	nameSource := display
	if nameSource == "" {
		nameSource = category
	}
	name := prefix(strings.TrimPrefix(slug(nameSource), "gemini-"))
	if nameSource == "" {
		name = prefix(strings.ToLower(modelID))
	}
	add(name)
	result := make([]string, 0, len(aliases))
	for alias := range aliases {
		result = append(result, alias)
	}
	sort.Strings(result)
	return name, result
}

func resolveGeminiModel(requested string, models []geminiModel) (geminiModel, error) {
	if len(models) == 0 {
		return geminiModel{}, &ModelSelectionError{Message: "no Gemini models available; refresh the authenticated session", Unavailable: true}
	}
	baseModel, _, _ := parseModelAndThinkingSuffix(requested)
	baseModel = strings.ToLower(strings.TrimSpace(baseModel))
	baseModel = strings.TrimPrefix(baseModel, "gemini-web/")
	baseModel = strings.TrimPrefix(baseModel, "google/")
	baseModel = strings.TrimPrefix(baseModel, "models/")
	if baseModel == "" {
		return models[0], nil
	}
	lookup := baseModel
	if lookup == "gemini-advanced" {
		lookup = "gemini-pro"
	}
	matching := func(match func(string) bool) []geminiModel {
		var found []geminiModel
		for _, model := range models {
			for _, name := range append([]string{model.ID, model.ModelID}, model.Aliases...) {
				if match(strings.ToLower(name)) {
					found = append(found, model)
					break
				}
			}
		}
		return found
	}
	var matches []geminiModel
	for _, model := range models {
		if strings.EqualFold(model.ID, lookup) || strings.EqualFold(model.ModelID, lookup) {
			matches = append(matches, model)
		}
	}
	if len(matches) == 0 {
		matches = matching(func(name string) bool { return name == lookup })
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	available := make([]string, 0, len(models))
	hasAuto := false
	for _, model := range models {
		available = append(available, model.ID)
		hasAuto = hasAuto || strings.EqualFold(model.ID, geminiAutoModelID)
	}
	if len(matches) > 1 {
		return geminiModel{}, &ModelSelectionError{Message: fmt.Sprintf("ambiguous Gemini model %q; available models: %s", requested, strings.Join(available, ", "))}
	}
	message := fmt.Sprintf("unsupported Gemini model %q; available models: %s", requested, strings.Join(available, ", "))
	if hasAuto {
		message += ". With " + geminiAutoModelID + ", Gemini Web chooses the model itself (Pro only when the account is allowed it); " +
			"request " + geminiAutoModelID + ", and on the OpenAI API set reasoning_effort (low, medium or high) to choose how deeply it thinks"
	}
	return geminiModel{}, &ModelSelectionError{Message: message}
}

func geminiArrayValue(values []any, index int) any {
	if index < len(values) {
		return values[index]
	}
	return nil
}

func geminiFirstString(values []any, indexes ...int) string {
	for _, index := range indexes {
		if value, ok := geminiArrayValue(values, index).(string); ok && strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func geminiInteger(value any) (int, bool) {
	switch number := value.(type) {
	case json.Number:
		result, err := strconv.Atoi(string(number))
		return result, err == nil
	case int:
		return number, true
	case int64:
		return int(number), true
	case float64:
		return int(number), true
	default:
		return 0, false
	}
}

func resolveAnonymousModel(requested string, defaultModel string) (string, int, int, map[int]int, error) {
	baseModel, thinkOverride, hasOverride := parseModelAndThinkingSuffix(requested)
	requested = strings.TrimPrefix(baseModel, "gemini-web/")

	if alias, ok := anonymousModelAliases[requested]; ok {
		requested = alias
	}
	cfg, ok := anonymousModels[requested]
	if !ok {
		fallback := defaultModel
		if alias, okAlias := anonymousModelAliases[fallback]; okAlias {
			fallback = alias
		}
		if fallbackCfg, okFallback := anonymousModels[fallback]; okFallback {
			cfg = fallbackCfg
			requested = fallback
		} else {
			cfg = anonymousModels[geminiAutoModelID]
			requested = geminiAutoModelID
		}
	}
	modeID := cfg.Mode
	thinkMode := cfg.Think
	if hasOverride {
		thinkMode = thinkOverride
	}
	return requested, modeID, thinkMode, cfg.Extra, nil
}

func thinkingLevelFromEffort(effort string) int {
	effort = strings.ToLower(strings.TrimSpace(effort))
	switch effort {
	case "low", "minimal", "none":
		return 1
	case "medium", "med":
		return 4
	case "high", "xhigh", "max":
		return 2
	default:
		return 0
	}
}

func parseModelAndThinkingSuffix(raw string) (baseModel string, thinkOverride int, hasOverride bool) {
	raw = strings.TrimSpace(raw)
	baseModel = raw

	// Check for @think=N suffix
	if idx := strings.LastIndex(raw, "@think="); idx >= 0 {
		thinkStr := raw[idx+7:]
		baseModel = raw[:idx]
		if val, err := strconv.Atoi(thinkStr); err == nil {
			thinkOverride = val
			hasOverride = true
		}
		return baseModel, thinkOverride, hasOverride
	}

	// Check for colon suffixes :low, :medium, :high (case-insensitive)
	lower := strings.ToLower(raw)
	if strings.HasSuffix(lower, ":high") {
		thinkOverride = 2
		hasOverride = true
		baseModel = raw[:len(raw)-5]
	} else if strings.HasSuffix(lower, ":medium") {
		thinkOverride = 4
		hasOverride = true
		baseModel = raw[:len(raw)-7]
	} else if strings.HasSuffix(lower, ":low") {
		thinkOverride = 1
		hasOverride = true
		baseModel = raw[:len(raw)-4]
	} else if strings.HasSuffix(lower, "(high)") {
		thinkOverride = 2
		hasOverride = true
		baseModel = raw[:len(raw)-6]
	} else if strings.HasSuffix(lower, "(medium)") {
		thinkOverride = 4
		hasOverride = true
		baseModel = raw[:len(raw)-8]
	} else if strings.HasSuffix(lower, "(low)") {
		thinkOverride = 1
		hasOverride = true
		baseModel = raw[:len(raw)-5]
	}

	baseModel = strings.TrimSpace(baseModel)
	return baseModel, thinkOverride, hasOverride
}

func extractPolicyThinkingLevels(status []any, modelID string) []string {
	// gemini-auto (8c46e95b1a07cecc auth / cf41b0e0dd7d53e5 anon) does not use explicit thinking levels
	if modelID == "gemini-auto" || modelID == "8c46e95b1a07cecc" || modelID == "cf41b0e0dd7d53e5" {
		return nil
	}

	policyArr, ok := geminiArrayValue(status, 24).([]any)
	if !ok || len(policyArr) == 0 {
		return []string{"low", "medium", "high"}
	}

	// Check for thinking level numbers in nested policy arrays
	// policyArr[0] is the policy string, subsequent entries may contain capability/thinking info
	for i := 1; i < len(policyArr); i++ {
		if nested, ok := policyArr[i].([]any); ok {
			var levels []int
			for _, v := range nested {
				if num, valid := geminiInteger(v); valid {
					levels = append(levels, num)
				}
			}
			if len(levels) > 0 {
				result := make([]string, 0, len(levels))
				for _, lvl := range levels {
					switch lvl {
					case 1:
						result = append(result, "low")
					case 4:
						result = append(result, "medium")
					case 2:
						result = append(result, "high")
					}
				}
				if len(result) > 0 {
					return result
				}
			}
		}
	}

	return []string{"low", "medium", "high"}
}

func toPublicModelInfo(m geminiModel) ModelInfo {
	thinkingLevels := m.Thinking.Levels
	if len(thinkingLevels) == 0 && !strings.EqualFold(m.ID, geminiAutoModelID) {
		thinkingLevels = []string{"low", "medium", "high"}
	}
	if thinkingLevels == nil {
		thinkingLevels = []string{}
	}
	return ModelInfo{
		ID:                         providerID + "/" + m.ID,
		Object:                     "model",
		OwnedBy:                    "google",
		DisplayName:                m.DisplayName,
		Name:                       m.ID,
		Description:                m.Description,
		SupportedGenerationMethods: []string{"chat-completions"},
		UserDefined:                false,
		Thinking: struct {
			Levels []string `json:"Levels"`
		}{Levels: thinkingLevels},
	}
}

func thinkingLevelToString(level int) string {
	switch level {
	case 1:
		return "low"
	case 2:
		return "high"
	case 4:
		return "medium"
	default:
		return "medium"
	}
}
