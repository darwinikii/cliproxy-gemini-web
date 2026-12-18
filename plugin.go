package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	methodPluginRegister        = "plugin.register"
	methodPluginReconfigure     = "plugin.reconfigure"
	methodModelRegister         = "model.register"
	methodModelStatic           = "model.static"
	methodModelForAuth          = "model.for_auth"
	methodModelRoute            = "model.route"
	methodExecutorIdentifier    = "executor.identifier"
	methodExecutorExecute       = "executor.execute"
	methodExecutorExecuteStream = "executor.execute_stream"
	methodExecutorCountTokens   = "executor.count_tokens"
	methodExecutorHTTPRequest   = "executor.http_request"
	methodManagementRegister    = "management.register"
	methodManagementHandle      = "management.handle"
	methodAuthIdentifier        = "auth.identifier"
	methodAuthParse             = "auth.parse"
	methodAuthRefresh           = "auth.refresh"
	methodQuotaIdentifier       = "quota.identifier"
	methodQuotaDescribe         = "quota.describe"
	methodQuotaFetch            = "quota.fetch"
	methodQuotaReset            = "quota.reset"
	methodHostStreamEmit        = "host.stream.emit"
	methodHostStreamClose       = "host.stream.close"
	methodRequestComplete       = "request.complete"
	methodCLIRegister           = "cli.register"
	methodCLIExecute            = "cli.execute"
	methodPluginQuiesce         = "plugin.quiesce"
	methodPluginShutdown        = "plugin.shutdown"
)

type envelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *envelopeError  `json:"error,omitempty"`
}

const (
	errorCodeRequestScoped = "request_scoped"
	errorCodeModelNotFound = "model_not_found"
	maxInlinePromptBytes   = 200_000
)

func emptyResponseError(promptLen int) *pluginError {
	if promptLen > maxInlinePromptBytes {
		return &pluginError{
			Code:       errorCodeRequestScoped,
			Message:    fmt.Sprintf("context_length_exceeded: prompt size (%d bytes) exceeds Gemini Web's inline limit; compact or shorten the conversation and retry", promptLen),
			HTTPStatus: http.StatusBadRequest,
			Retryable:  false,
		}
	}
	return &pluginError{
		Code:       "gemini_empty_response",
		Message:    "Gemini Web returned an empty response",
		HTTPStatus: http.StatusBadGateway,
		Retryable:  true,
	}
}

func classifyExecutionError(err error) *pluginError {
	if errors.Is(err, errGeminiErrorReply) {
		return &pluginError{
			Code:       "gemini_error_reply",
			Message:    err.Error(),
			HTTPStatus: http.StatusBadGateway,
			Retryable:  true,
		}
	}
	if errors.Is(err, errStreamStalled) {
		return &pluginError{
			Code:       "gemini_stream_stalled",
			Message:    err.Error(),
			HTTPStatus: http.StatusBadGateway,
			Retryable:  true,
		}
	}
	if strings.Contains(err.Error(), "status: 401") || strings.Contains(err.Error(), "status: 403") {
		return &pluginError{
			Code:       "gemini_auth_error",
			Message:    err.Error(),
			HTTPStatus: http.StatusBadGateway,
			Retryable:  true,
		}
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return &pluginError{
			Code:       "gemini_upstream_timeout",
			Message:    err.Error(),
			HTTPStatus: http.StatusBadGateway,
			Retryable:  true,
		}
	}
	if strings.Contains(err.Error(), "status: 429") || strings.Contains(err.Error(), "status: 502") || strings.Contains(err.Error(), "status: 503") {
		return &pluginError{
			Code:       "gemini_upstream_error",
			Message:    err.Error(),
			HTTPStatus: http.StatusBadGateway,
			Retryable:  true,
		}
	}
	return &pluginError{
		Code:       "execution_failed",
		Message:    err.Error(),
		HTTPStatus: http.StatusInternalServerError,
		Retryable:  false,
	}
}

type envelopeError struct {
	Code              string `json:"code"`
	Message           string `json:"message"`
	Retryable         bool   `json:"retryable,omitempty"`
	HTTPStatus        int    `json:"http_status,omitempty"`
	RetryAfterSeconds int    `json:"retry_after_seconds,omitempty"`
}

type pluginError struct {
	Code              string
	Message           string
	HTTPStatus        int
	Retryable         bool
	RetryAfterSeconds int
}

func (e *pluginError) Error() string { return e.Message }

func (e *pluginError) envelopeError() *envelopeError {
	return &envelopeError{
		Code:              e.Code,
		Message:           e.Message,
		Retryable:         e.Retryable,
		HTTPStatus:        e.HTTPStatus,
		RetryAfterSeconds: e.RetryAfterSeconds,
	}
}

func asPluginError(err error) *pluginError {
	if err == nil {
		return &pluginError{Code: "plugin_error", Message: "unknown error", HTTPStatus: 500}
	}
	var pe *pluginError
	if errors.As(err, &pe) {
		return pe
	}
	return &pluginError{Code: "plugin_error", Message: err.Error(), HTTPStatus: 500}
}

func pError(code, message string, status int) error {
	return &pluginError{Code: code, Message: message, HTTPStatus: status}
}

func pRetryableError(code, message string, status int) error {
	return &pluginError{Code: code, Message: message, HTTPStatus: status, Retryable: true}
}

type lifecycleRequest struct {
	ConfigYAML    []byte `json:"config_yaml"`
	SchemaVersion uint32 `json:"schema_version"`
}

type registration struct {
	SchemaVersion uint32                 `json:"schema_version"`
	Metadata      metadata               `json:"metadata"`
	Capabilities  registrationCapability `json:"capabilities"`
}

type metadata struct {
	Name             string
	Version          string
	Author           string
	GitHubRepository string
	Logo             string
	ConfigFields     []configField
}

type configField struct {
	Name        string
	Type        string
	Default     any
	EnumValues  []string
	Description string
}

type registrationCapability struct {
	Scheduler                 bool     `json:"scheduler"`
	SchedulerAcrossPriorities bool     `json:"scheduler_across_priorities"`
	RequestInterceptor        bool     `json:"request_interceptor"`
	ModelRegistrar            bool     `json:"model_registrar"`
	ModelProvider             bool     `json:"model_provider"`
	ModelRouter               bool     `json:"model_router"`
	Executor                  bool     `json:"executor"`
	ExecutorModelScope        string   `json:"executor_model_scope"`
	ExecutorInputFormats      []string `json:"executor_input_formats"`
	ExecutorOutputFormats     []string `json:"executor_output_formats"`
	ManagementAPI             bool     `json:"management_api"`
	QuotaProvider             bool     `json:"quota_provider"`
	AuthProvider              bool     `json:"auth_provider"`
	RequestLifecyclePlugin    bool     `json:"request_lifecycle_plugin"`
	CommandLinePlugin         bool     `json:"command_line_plugin"`
}

type identifierResponse struct {
	Identifier string `json:"identifier"`
}

type modelRegistrationResponse struct {
	Provider string      `json:"Provider"`
	Models   []ModelInfo `json:"Models"`
}

type modelResponse struct {
	Provider string      `json:"Provider"`
	Models   []ModelInfo `json:"Models"`
}

type authModelRequest struct {
	AuthID       string
	AuthProvider string
	Metadata     map[string]any
	Host         hostConfigSummary
}

type modelRouteRequest struct {
	RequestedModel     string
	RequestedModelAlt  string `json:"requested_model,omitempty"`
	Model              string `json:"model,omitempty"`
	PluginID           string
	AvailableProviders []string
	Headers            http.Header
	Body               []byte
	Metadata           map[string]any
}

type modelRouteResponse struct {
	Handled     bool
	TargetKind  string
	Target      string
	TargetModel string
	Reason      string
}

type cliFlagSpec struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type cliRegisterResponse struct {
	Flags []cliFlagSpec `json:"flags,omitempty"`
}

type cliExecuteRequest struct {
	Flag string   `json:"flag,omitempty"`
	Args []string `json:"args,omitempty"`
}

type cliExecuteResponse struct {
	ExitCode int    `json:"exit_code"`
	Output   string `json:"output,omitempty"`
}

func handleModelRoute(req modelRouteRequest) modelRouteResponse {
	raw := strings.TrimSpace(nonEmpty(req.RequestedModel, nonEmpty(req.RequestedModelAlt, req.Model)))
	if raw == "" {
		return modelRouteResponse{Handled: false}
	}
	lower := strings.ToLower(raw)
	hadPrefix := false
	clean := lower
	for _, prefix := range []string{"gemini-web/", "google/", "models/"} {
		if strings.HasPrefix(clean, prefix) {
			clean = strings.TrimPrefix(clean, prefix)
			hadPrefix = true
			break
		}
	}
	clean = strings.TrimSpace(clean)
	if clean == "" {
		return modelRouteResponse{Handled: false}
	}

	// Parse thinking suffix for routing matching (keep original clean for TargetModel)
	baseClean, _, _ := parseModelAndThinkingSuffix(clean)

	known := false
	hasAnonClient := false
	for _, client := range getAllClients() {
		if client.anonymous {
			hasAnonClient = true
		}
		for _, m := range client.ListModels() {
			if strings.EqualFold(m.ID, baseClean) || strings.EqualFold(m.ModelID, baseClean) {
				known = true
				break
			}
			for _, alias := range m.Aliases {
				if strings.EqualFold(alias, baseClean) {
					known = true
					break
				}
			}
			if known {
				break
			}
		}
		if known {
			break
		}
	}
	if !known {
		if _, ok := anonymousModels[baseClean]; ok && baseClean != "gemini-flash-lite" {
			known = true
		} else if currentConfig().AllowAnonymous || hasAnonClient {
			if _, ok := anonymousModels[baseClean]; ok {
				known = true
			} else if _, ok := anonymousModelAliases[baseClean]; ok {
				known = true
			}
		}
	}
	if !known && hadPrefix && strings.HasPrefix(lower, "gemini-web/") {
		known = true
	}
	if !known {
		return modelRouteResponse{Handled: false}
	}

	target := strings.TrimSpace(req.PluginID)
	if target == "" {
		target = pluginID
	}

	return modelRouteResponse{
		Handled:     true,
		TargetKind:  "self",
		Target:      target,
		TargetModel: baseClean, // return base model (without thinking suffix) for CLIProxyAPI catalog matching
		Reason:      "routed to cliproxy-gemini-web",
	}
}

type rpcExecutorRequest struct {
	AuthID          string
	AuthProvider    string
	AuthMetadata    map[string]any
	Model           string
	Format          string
	Stream          bool
	Alt             string
	Headers         http.Header
	OriginalRequest []byte
	SourceFormat    string
	Payload         []byte
	Metadata        map[string]any
	StreamID        string `json:"stream_id,omitempty"`
	HostCallbackID  string `json:"host_callback_id,omitempty"`
}

type executorResponse struct {
	Payload  []byte         `json:"Payload"`
	Headers  http.Header    `json:"Headers,omitempty"`
	Metadata map[string]any `json:"Metadata,omitempty"`
}

type executorStreamResponse struct {
	Headers http.Header   `json:"headers,omitempty"`
	Chunks  []streamChunk `json:"chunks,omitempty"`
}

type streamChunk struct {
	Payload []byte
	Err     error
}

type executorHTTPResponse struct {
	StatusCode int
	Headers    http.Header
	Body       []byte
}

type streamEmitRequest struct {
	StreamID string `json:"stream_id"`
	Payload  []byte `json:"payload,omitempty"`
	Error    string `json:"error,omitempty"`
}

type streamCloseRequest struct {
	StreamID    string         `json:"stream_id"`
	Error       string         `json:"error,omitempty"`
	ErrorDetail *envelopeError `json:"error_detail,omitempty"`
}

func handleMethod(method string, request []byte) ([]byte, error) {
	switch method {
	case methodPluginRegister, methodPluginReconfigure:
		var req lifecycleRequest
		if len(request) > 0 {
			if err := json.Unmarshal(request, &req); err != nil {
				return nil, pError("invalid_config", "could not decode plugin configuration: "+err.Error(), 400)
			}
		}
		cfg, err := parsePluginConfig(req.ConfigYAML)
		if err != nil {
			return nil, pError("invalid_config", err.Error(), 400)
		}
		setConfig(cfg)
		if currentAuthDir() == "" {
			setAuthDir(resolveAuthDir(req.ConfigYAML))
		}
		ensureAuthFile(req.ConfigYAML, cfg)
		return okEnvelope(pluginRegistration())

	case methodModelRegister:
		return okEnvelope(modelRegistrationResponse{Provider: providerID, Models: cachedEnabledModels(currentConfig())})

	case methodModelStatic:
		return okEnvelope(modelResponse{Provider: providerID, Models: cachedEnabledModels(currentConfig())})

	case methodModelForAuth:
		var req authModelRequest
		if err := json.Unmarshal(request, &req); err != nil {
			return nil, pError("invalid_request", "could not decode auth model request: "+err.Error(), 400)
		}
		rememberAuthDir(req.Host.AuthDir)
		reconcileAccounts()
		cfg, err := withAccount(currentConfig(), req.Metadata)
		if err != nil {
			return nil, err
		}
		models, _, ok := loadCatalogWithAuth(cfg, req.Metadata)
		if !ok {
			return nil, pRetryableError("gemini_web_model_discovery_failed", "gemini-web listed no models for the process home", http.StatusServiceUnavailable)
		}
		return okEnvelope(modelResponse{Provider: providerID, Models: cloneModels(models)})

	case methodModelRoute:
		var req modelRouteRequest
		if len(request) > 0 {
			if err := json.Unmarshal(request, &req); err != nil {
				return nil, pError("invalid_request", "could not decode model route request: "+err.Error(), 400)
			}
		}
		return okEnvelope(handleModelRoute(req))

	case methodExecutorIdentifier:
		return okEnvelope(identifierResponse{Identifier: providerID})

	case methodExecutorExecute:
		var req rpcExecutorRequest
		if err := json.Unmarshal(request, &req); err != nil {
			return nil, pError("invalid_request", "could not decode executor request: "+err.Error(), 400)
		}
		resp, err := executeNonStream(req)
		if err != nil {
			return nil, err
		}
		return okEnvelope(resp)

	case methodExecutorExecuteStream:
		var req rpcExecutorRequest
		if err := json.Unmarshal(request, &req); err != nil {
			return nil, pError("invalid_request", "could not decode streaming executor request: "+err.Error(), 400)
		}
		if strings.TrimSpace(req.StreamID) == "" {
			return nil, pError("stream_unavailable", "CLIProxyAPI did not provide a plugin stream ID", 500)
		}
		cfg, err := withAccount(currentConfig(), req.AuthMetadata)
		if err != nil {
			return nil, err
		}
		safeGo("executeStream", func() { executeStream(req, cfg) })
		headers := http.Header{"Content-Type": []string{"text/event-stream"}}
		return okEnvelope(executorStreamResponse{Headers: headers})

	case methodExecutorCountTokens:
		var req rpcExecutorRequest
		if err := json.Unmarshal(request, &req); err != nil {
			return nil, pError("invalid_request", "could not decode count-tokens request: "+err.Error(), 400)
		}
		estimated := countTokens(req)
		payload, _ := json.Marshal(map[string]int{"total_tokens": estimated})
		return okEnvelope(executorResponse{Payload: payload, Headers: http.Header{"Content-Type": []string{"application/json"}}})

	case methodExecutorHTTPRequest:
		body, _ := json.Marshal(map[string]any{
			"error": map[string]string{
				"message": "raw executor HTTP bridging is not supported by cliproxy-gemini-web",
				"type":    "unsupported_operation",
			},
		})
		return okEnvelope(executorHTTPResponse{
			StatusCode: http.StatusNotImplemented,
			Headers:    http.Header{"Content-Type": []string{"application/json"}},
			Body:       body,
		})

	case methodManagementRegister:
		return okEnvelope(managementRegistration())

	case methodManagementHandle:
		var req managementRequest
		if err := json.Unmarshal(request, &req); err != nil {
			return nil, pError("invalid_request", "could not decode management request: "+err.Error(), 400)
		}
		return okEnvelope(handleManagement(req))

	case methodAuthIdentifier:
		return okEnvelope(identifierResponse{Identifier: providerID})

	case methodAuthParse:
		var req authParseRequest
		if err := json.Unmarshal(request, &req); err != nil {
			return nil, pError("invalid_request", "could not decode auth parse request: "+err.Error(), 400)
		}
		rememberAuthDir(req.Host.AuthDir)
		reconcileAccounts()
		return okEnvelope(parseGeminiWebAuth(req))

	case methodAuthRefresh:
		var req authRefreshRequest
		if len(request) > 0 {
			if err := json.Unmarshal(request, &req); err != nil {
				return nil, pError("invalid_request", "could not decode auth refresh request: "+err.Error(), 400)
			}
		}
		return okEnvelope(refreshGeminiWebAuth(req))

	case methodQuotaIdentifier:
		return okEnvelope(identifierResponse{Identifier: providerID})

	case methodQuotaDescribe:
		return okEnvelope(quotaDescribeResponse{
			SupportedProviders: []string{providerID},
			DisplayName:        "Gemini Web",
			SupportsReset:      true,
		})

	case methodQuotaFetch:
		var req quotaFetchRequest
		if len(request) > 0 {
			if err := json.Unmarshal(request, &req); err != nil {
				return nil, pError("invalid_request", "could not decode quota fetch request: "+err.Error(), 400)
			}
		}
		cfg, err := withAccount(currentConfig(), req.Metadata)
		if err != nil {
			return nil, err
		}
		clientKey := getClientKey(cfg, req.Metadata)
		client, err := getOrCreateClient(currentConfig(), req.Metadata)
		if err != nil {
			return nil, pError("quota_fetch_failed", err.Error(), http.StatusInternalServerError)
		}
		if !client.anonymous && !client.IsHealthy() {
			initCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			_ = client.Init(initCtx)
			cancel()
		}
		return okEnvelope(buildQuotaForClient(context.Background(), clientKey, client))

	case methodQuotaReset:
		var req quotaFetchRequest
		if len(request) > 0 {
			_ = json.Unmarshal(request, &req)
		}
		clientKey := ""
		if len(req.Metadata) > 0 {
			if cfg, err := withAccount(currentConfig(), req.Metadata); err == nil {
				clientKey = getClientKey(cfg, req.Metadata)
			}
		}
		resetQuotaCooldowns(clientKey)
		return okEnvelope(quotaResetResponse{
			Success: true,
			Message: "Cleared local Gemini Web quota cooldowns",
		})

	case methodRequestComplete:
		return okEnvelope(struct{}{})

	case methodCLIRegister, "command_line.register":
		return okEnvelope(cliRegisterResponse{
			Flags: []cliFlagSpec{
				{
					Name:        "gemini-web-status",
					Description: "Print a JSON status summary of configured Gemini Web accounts",
				},
			},
		})

	case methodCLIExecute, "command_line.execute":
		var req cliExecuteRequest
		if len(request) > 0 {
			_ = json.Unmarshal(request, &req)
		}
		flag := strings.TrimPrefix(strings.TrimSpace(req.Flag), "--")
		if flag != "" && flag != "gemini-web-status" {
			return okEnvelope(cliExecuteResponse{
				ExitCode: 1,
				Output:   fmt.Sprintf("unknown flag %q", req.Flag),
			})
		}
		statusResp := handleStatus(managementRequest{Method: http.MethodGet, Path: managementStatusPath})
		return okEnvelope(cliExecuteResponse{
			ExitCode: 0,
			Output:   string(statusResp.Body),
		})

	case methodPluginQuiesce:
		drainClients(10 * time.Minute)
		return okEnvelope(struct{}{})

	case methodPluginShutdown:
		shutdownAllClients()
		return okEnvelope(struct{}{})

	default:
		return nil, pError("unknown_method", fmt.Sprintf("unknown plugin method %q", method), 404)
	}
}

func okEnvelope(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.Marshal(envelope{OK: true, Result: raw})
}

func mustErrorEnvelope(pe *pluginError) []byte {
	raw, _ := json.Marshal(envelope{OK: false, Error: pe.envelopeError()})
	return raw
}

func nonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) != "" {
		return s
	}
	return fallback
}

// extractModelFromPayload extracts the "model" field from a JSON request payload.
func extractModelFromPayload(payload []byte) string {
	var req struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(payload, &req); err != nil {
		return ""
	}
	return strings.TrimSpace(req.Model)
}

func withAccount(cfg pluginConfig, authMetadata map[string]any) (pluginConfig, error) {
	if authMetadata == nil {
		return cfg, nil
	}
	if cookies, _ := authMetadata["cookies"].(string); cookies != "" {
		cfg.Cookies = cookies
	}
	if psid, _ := authMetadata["secure_1psid"].(string); psid != "" {
		cfg.Secure1PSID = psid
	}
	if psidts, _ := authMetadata["secure_1psidts"].(string); psidts != "" {
		cfg.Secure1PSIDTS = psidts
	}
	if authUser, _ := authMetadata["auth_user"].(string); authUser != "" {
		cfg.AuthUser = authUser
	}
	if proxy, _ := authMetadata["proxy"].(string); proxy != "" {
		cfg.Proxy = proxy
	}
	if anonymous, _ := authMetadata["anonymous"].(bool); anonymous {
		cfg.AllowAnonymous = true
	}
	return cfg, nil
}

func loadCatalog(cfg pluginConfig) ([]ModelInfo, []string, bool) {
	return loadCatalogWithAuth(cfg, nil)
}

func loadCatalogWithAuth(cfg pluginConfig, authMetadata map[string]any) ([]ModelInfo, []string, bool) {
	client, err := getOrCreateClient(cfg, authMetadata)
	if err != nil || client == nil {
		return nil, nil, false
	}
	if len(client.ListModels()) == 0 {
		initCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		err := client.Init(initCtx)
		cancel()
		if err != nil && !cfg.AllowAnonymous {
			return nil, nil, false
		}
	}
	clients := map[string]*Client{"selected": client}

	var allModels []ModelInfo
	seenModelIDs := make(map[string]bool)
	for _, client := range clients {
		for _, m := range client.ListModels() {
			modelID := providerID + "/" + m.ID
			if seenModelIDs[modelID] {
				continue
			}
			allModels = append(allModels, toPublicModelInfo(m))
			seenModelIDs[modelID] = true
		}
	}

	if cfg.AllowAnonymous && len(allModels) == 0 {
		for _, name := range advertisedAnonymousModels {
			modelID := providerID + "/" + name
			if seenModelIDs[modelID] {
				continue
			}
			allModels = append(allModels, ModelInfo{
				ID:                         modelID,
				Object:                     "model",
				OwnedBy:                    "google",
				DisplayName:                name,
				Name:                       name,
				Description:                name,
				SupportedGenerationMethods: []string{"chat-completions"},
				UserDefined:                false,
				Thinking: struct {
					Levels []string `json:"Levels"`
				}{Levels: []string{}},
			})
			seenModelIDs[modelID] = true
		}
	}

	if len(allModels) == 0 {
		return nil, nil, false
	}
	return allModels, nil, true
}

func reconcileAccounts() {
	authDir := currentAuthDir()
	if authDir == "" {
		cleanupClientPool(nil, maxClientPoolSize)
		return
	}
	entries, err := os.ReadDir(authDir)
	if err != nil {
		cleanupClientPool(nil, maxClientPoolSize)
		return
	}

	cfg := currentConfig()
	activeKeys := make(map[string]bool)
	if cfg.Cookies != "" || cfg.Secure1PSID != "" {
		activeKeys[getClientKey(cfg, nil)] = true
	}
	if cfg.AllowAnonymous {
		activeKeys["anonymous"] = true
	}

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(authDir, entry.Name()))
		if err != nil {
			continue
		}
		var meta map[string]any
		if json.Unmarshal(data, &meta) != nil || meta == nil {
			continue
		}
		if typ, _ := meta["type"].(string); !strings.EqualFold(typ, providerID) {
			continue
		}
		if disabled, _ := meta["disabled"].(bool); disabled {
			continue
		}
		if anonymous, _ := meta["anonymous"].(bool); anonymous {
			activeKeys["anonymous"] = true
			continue
		}
		accountCfg, err := withAccount(cfg, meta)
		if err != nil {
			continue
		}
		activeKeys[getClientKey(accountCfg, meta)] = true
	}

	cleanupClientPool(activeKeys, maxClientPoolSize)
}

func executeNonStream(req rpcExecutorRequest) (executorResponse, error) {
	cfg := currentConfig()
	authMetadata := req.AuthMetadata

	// Apply auth metadata to config
	cfg, err := withAccount(cfg, authMetadata)
	if err != nil {
		return executorResponse{}, err
	}

	// Decode and validate request using detected protocol
	protocol := detectProtocol(req.Format, req.SourceFormat, req.Payload)
	chatReq, err := decodeExecutorRequest(protocol, req.Payload, req.Model, cfg.DefaultModel)
	if err != nil {
		return executorResponse{}, err
	}

	ctx := context.Background()
	client, err := getClientForRequest(cfg, authMetadata)
	if err != nil {
		return executorResponse{}, err
	}

	clientKey := getClientKey(cfg, authMetadata)
	sessionModelKey := normalizeSessionModelKey(chatReq.Model, cfg.DefaultModel)
	var metadata []interface{}
	var matchedIdx int
	var isEmptyRetry bool
	client, clientKey, metadata, matchedIdx, _, isEmptyRetry = resolveSessionAffinity(cfg, &chatReq, client, clientKey, sessionModelKey)

	// Initialize anonymous clients lazily once for dynamic discovery; initialize authenticated clients if unhealthy
	if client.anonymous {
		client.ensureAnonymousInit(ctx)
	} else if !client.IsHealthy() {
		ctxInit, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := client.Init(ctxInit); err != nil {
			return executorResponse{}, pRetryableError("gemini_web_init_failed", err.Error(), http.StatusBadGateway)
		}
	}

	prompt, staged, err := applyPromptBudgetWithStage(chatReq, matchedIdx, false, cfg.MaxPromptBytes, cfg.MaxPromptAction)
	if err != nil {
		return executorResponse{}, err
	}

	files, err := client.extractImageURLsFromMessages(ctx, chatReq.Messages)
	if err != nil {
		return executorResponse{}, err
	}

	uploadedFiles, err := client.uploadRequestFiles(ctx, files, client.CookieHeader())
	if err != nil {
		return executorResponse{}, err
	}

	if staged != nil {
		if client.anonymous {
			if fallbackPrompt, fbErr := applyPromptBudget(chatReq, matchedIdx, false, cfg.MaxPromptBytes, "trim"); fbErr == nil {
				prompt = fallbackPrompt
			}
		} else {
			if stagedUploaded, stageErr := client.uploadRequestFiles(ctx, []uploadInput{*staged}, client.CookieHeader()); stageErr == nil {
				uploadedFiles = append(uploadedFiles, stagedUploaded...)
			} else if fallbackPrompt, fbErr := applyPromptBudget(chatReq, matchedIdx, false, cfg.MaxPromptBytes, "trim"); fbErr == nil {
				prompt = fallbackPrompt
			}
		}
	}

	if isEmptyRetry {
		prompt += "\n[Note: The previous attempt for this turn returned an empty response. Please answer the latest message now.]\n"
	}

	var model geminiModel
	var thinkingLevel int
	var temporary bool

	cfgModel := chatReq.Model
	if cfgModel == "" {
		cfgModel = cfg.DefaultModel
	}
	// If the original request payload contains a model with a thinking suffix (e.g., "gemini-auto:high"),
	// prefer it over the decoded chatReq.Model so the suffix reaches resolveGeminiModel / thinking logic.
	if rawPayloadModel := extractModelFromPayload(req.Payload); rawPayloadModel != "" {
		if _, _, hasSuffix := parseModelAndThinkingSuffix(rawPayloadModel); hasSuffix {
			// Strip known prefixes before using as cfgModel
			cfgModel = strings.TrimPrefix(rawPayloadModel, "gemini-web/")
			cfgModel = strings.TrimPrefix(cfgModel, "google/")
			cfgModel = strings.TrimPrefix(cfgModel, "models/")
			cfgModel = strings.TrimSpace(cfgModel)
		}
	}

	var extra map[int]int
	var resolvedModel string
	var modeID int
	var thinkMode int

	if client.anonymous {
		discovered := client.ListModels()
		if len(discovered) > 0 {
			if resolved, dynErr := resolveGeminiModel(cfgModel, discovered); dynErr == nil {
				model = resolved
				_, suffixThink, hasSuffix := parseModelAndThinkingSuffix(cfgModel)
				if hasSuffix {
					thinkingLevel = suffixThink
				} else {
					thinkingLevel = thinkingLevelFromEffort(chatReq.ReasoningEffort)
				}
				if thinkingLevel == 0 {
					thinkingLevel = thinkingLevelFromEffort(cfg.ReasoningEffort)
				}
				if thinkingLevel == 0 {
					thinkingLevel = 4
				}
				temporary = cfg.TemporaryChats || !cfg.SaveHistory
			}
		}
		if model.ID == "" {
			resolvedModel, modeID, thinkMode, extra, err = resolveAnonymousModel(cfgModel, cfg.DefaultModel)
			if err != nil {
				return executorResponse{}, err
			}
			model = geminiModel{
				ModelInfo: ModelInfo{
					ID:                         resolvedModel,
					Object:                     "model",
					OwnedBy:                    "google",
					DisplayName:                resolvedModel,
					Name:                       resolvedModel,
					Description:                resolvedModel,
					SupportedGenerationMethods: []string{"chat-completions"},
					UserDefined:                false,
				},
				ModelID:     resolvedModel,
				ModelNumber: modeID,
			}
			_, _, hasSuffix := parseModelAndThinkingSuffix(cfgModel)
			thinkingLevel = thinkMode
			if !hasSuffix {
				if effortThink := thinkingLevelFromEffort(chatReq.ReasoningEffort); effortThink > 0 {
					thinkingLevel = effortThink
				} else if cfgThink := thinkingLevelFromEffort(cfg.ReasoningEffort); cfgThink > 0 {
					thinkingLevel = cfgThink
				}
			}
			temporary = cfg.TemporaryChats || !cfg.SaveHistory
		}
	} else {
		resolvedModel, err := resolveGeminiModel(cfgModel, client.ListModels())
		if err != nil {
			var mse *ModelSelectionError
			if errors.As(err, &mse) {
				if mse.Unavailable {
					return executorResponse{}, pRetryableError("model_unavailable", err.Error(), http.StatusServiceUnavailable)
				}
				return executorResponse{}, pError(errorCodeModelNotFound, err.Error(), http.StatusNotFound)
			}
			return executorResponse{}, err
		}
		model = resolvedModel
		// Parse thinking suffix from model name with priority: suffix > ReasoningEffort > config > default(4)
		_, suffixThink, hasSuffix := parseModelAndThinkingSuffix(cfgModel)
		if hasSuffix {
			thinkingLevel = suffixThink
		} else {
			thinkingLevel = thinkingLevelFromEffort(chatReq.ReasoningEffort)
		}
		if thinkingLevel == 0 {
			thinkingLevel = thinkingLevelFromEffort(cfg.ReasoningEffort)
		}
		if thinkingLevel == 0 {
			thinkingLevel = 4
		}
		temporary = cfg.TemporaryChats || !cfg.SaveHistory
	}

	maxRetries := cfg.MaxRetries
	if maxRetries <= 0 {
		maxRetries = 1
	}

	var finalText, finalReasoning string
	var finalUsage map[string]int
	var finalCid, finalRid, finalRcid string
	var lastErr error
	var actualModel string
	refreshedSessionOnce := false

	for attempt := 1; attempt <= maxRetries; attempt++ {
		if attempt > 1 {
			backoff := time.Duration(1<<uint(attempt-2)) * time.Second
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
				return executorResponse{}, ctx.Err()
			}
		}

		finalText, finalReasoning, _, finalUsage, finalCid, finalRid, finalRcid, actualModel, lastErr = executeGeminiNonStream(ctx, client, prompt, model, thinkingLevel, metadata, uploadedFiles, temporary, extra)
		if lastErr == nil {
			break
		}

		// Smart BardErrorInfo classification & recovery
		var bardErr *bardError
		if errors.As(lastErr, &bardErr) {
			isAuth, isRateLimit, isTransient := classifyBardError(bardErr)
			if isAuth && !refreshedSessionOnce && !client.anonymous {
				refreshedSessionOnce = true
				ctxRefresh, cancel := context.WithTimeout(ctx, 30*time.Second)
				refreshErr := client.RefreshSession(ctxRefresh)
				cancel()
				if refreshErr == nil {
					continue // retry once with refreshed session
				}
			}
			if isRateLimit {
				recordQuotaRateLimit(clientKey, model.ID, 0)
				return executorResponse{}, pRetryableError("gemini_rate_limit", bardErr.Error(), http.StatusTooManyRequests)
			}
			if isTransient {
				// Retry with backoff on transient errors
				continue
			}
			// Non-retryable bard error
			return executorResponse{}, pRetryableError("gemini_error", bardErr.Error(), http.StatusBadGateway)
		}
		if errors.Is(lastErr, errGeminiErrorReply) {
			continue
		}
		var netErr net.Error
		if errors.As(lastErr, &netErr) && netErr.Timeout() {
			continue
		}
		if strings.Contains(lastErr.Error(), "status: 401") && !refreshedSessionOnce && !client.anonymous {
			refreshedSessionOnce = true
			client.mu.Lock()
			client.healthy = false
			client.mu.Unlock()
			ctxInit, cancel := context.WithTimeout(ctx, 30*time.Second)
			initErr := client.Init(ctxInit)
			cancel()
			if initErr == nil {
				if attempt == maxRetries {
					attempt--
				}
				continue
			}
			break
		}
		if strings.Contains(lastErr.Error(), "status: 429") || strings.Contains(lastErr.Error(), "status: 502") || strings.Contains(lastErr.Error(), "status: 503") {
			if strings.Contains(lastErr.Error(), "status: 429") {
				recordQuotaRateLimit(clientKey, model.ID, 0)
			}
			continue
		}
		break
	}

	if lastErr != nil {
		return executorResponse{}, classifyExecutionError(lastErr)
	}

	// Parse tool calls from response if tools were provided
	var toolCalls []openAIToolCall
	tcMode, _ := parseToolChoice(chatReq.ToolChoice)
	if len(chatReq.Tools) > 0 && tcMode != "none" {
		rawText := finalText
		toolCalls, finalText, _ = parseToolCallsWithSchema(rawText, chatReq.Tools)
		if len(toolCalls) == 0 {
			if failureReason := diagnoseToolCallFailure(rawText, chatReq.Tools); failureReason != "" {
				retryPrompt := buildToolCallRetryPrompt(failureReason, chatReq.Tools)
				var retryMetadata []interface{}
				retryInput := retryPrompt
				if !cfg.TemporaryChats && finalCid != "" {
					retryMetadata = []interface{}{finalCid, finalRid, finalRcid}
				} else {
					retryInput = prompt + rawText + "\n<|im_end|>\n<|im_start|>user\n" + retryPrompt + "\n<|im_end|>\n<|im_start|>assistant\n"
				}
				retryText, retryReasoning, _, retryUsage, retryCid, retryRid, retryRcid, retryActualModel, retryErr := executeGeminiNonStream(ctx, client, retryInput, model, thinkingLevel, retryMetadata, nil, temporary, extra)
				if retryErr == nil {
					if retryCid != "" {
						finalCid, finalRid, finalRcid = retryCid, retryRid, retryRcid
					}
					if retryActualModel != "" {
						actualModel = retryActualModel
					}
					if retryUsage != nil {
						finalUsage = retryUsage
					}
					if retryCalls, retryCleaned, ok := parseToolCallsWithSchema(retryText, chatReq.Tools); ok && len(retryCalls) > 0 {
						toolCalls = retryCalls
						finalText = retryCleaned
						if strings.TrimSpace(retryReasoning) != "" {
							finalReasoning = retryReasoning
						}
					} else if strings.TrimSpace(retryCleaned) != "" && diagnoseToolCallFailure(retryText, chatReq.Tools) == "" {
						finalText = retryCleaned
						if strings.TrimSpace(retryReasoning) != "" {
							finalReasoning = retryReasoning
						}
					}
				}
			}
		}
	}
	finalText = stripPromptTagHallucinations(finalText)
	if len(toolCalls) == 0 {
		finalText = cleanJSONResponse(finalText, chatReq.ResponseFormat)
		finalText = applyStopSequences(finalText, chatReq.Stop)
	}

	if strings.TrimSpace(finalText) == "" && len(toolCalls) == 0 && strings.TrimSpace(finalReasoning) == "" {
		if !cfg.TemporaryChats {
			cid, rid, rcid := finalCid, finalRid, finalRcid
			if cid == "" && len(metadata) >= 3 {
				cid, _ = metadata[0].(string)
				rid, _ = metadata[1].(string)
				rcid, _ = metadata[2].(string)
			}
			if cid != "" {
				storedToolsHash := ""
				if len(chatReq.Tools) > 0 && tcMode != "none" {
					storedToolsHash = toolsSpecHash(chatReq.Tools)
				}
				storeEmptyRetrySession(clientKey, sessionModelKey, chatReq.Messages, cid, rid, rcid, storedToolsHash)
			}
		}
		return executorResponse{}, emptyResponseError(len(prompt))
	}

	// Consistent usage estimation: if finalUsage is nil, estimate from prompt/completion
	if finalUsage == nil {
		promptToks := estimateTokens(prompt)
		compToks := estimateTokens(finalText + finalReasoning)
		finalUsage = map[string]int{
			"prompt_tokens":     promptToks,
			"completion_tokens": compToks,
			"total_tokens":      promptToks + compToks,
		}
	} else if finalUsage["prompt_tokens"] == 0 && prompt != "" {
		// If usage exists but prompt_tokens is 0, estimate it
		finalUsage["prompt_tokens"] = estimateTokens(prompt)
		finalUsage["total_tokens"] = finalUsage["prompt_tokens"] + finalUsage["completion_tokens"]
	}

	totalTokens := 0
	if finalUsage != nil {
		totalTokens = finalUsage["total_tokens"]
	}
	recordQuotaSuccess(clientKey, model.ID, actualModel, totalTokens)

	conversationID := ""
	if finalCid != "" || finalRid != "" || finalRcid != "" {
		conversationID = fmt.Sprintf("%s|%s|%s", finalCid, finalRid, finalRcid)
	}

	if !cfg.TemporaryChats && finalCid != "" {
		storedToolsHash := ""
		if len(chatReq.Tools) > 0 && tcMode != "none" {
			storedToolsHash = toolsSpecHash(chatReq.Tools)
		}
		storeAutoSession(clientKey, sessionModelKey, chatReq.Messages, finalText, toolCalls, finalCid, finalRid, finalRcid, storedToolsHash)
	}

	var payload []byte
	switch protocol {
	case protocolAnthropic:
		payload, err = buildAnthropicResponse(model.ID, finalText, finalReasoning, toolCalls, finalUsage)
	case protocolResponses:
		payload, err = buildResponsesResponse(model.ID, finalText, finalReasoning, toolCalls, finalUsage)
	case protocolGemini:
		payload, err = buildGeminiNativeResponse(finalText, finalReasoning, toolCalls, finalUsage)
	default:
		payload, err = buildOpenAIResponse(model.ID, finalText, finalReasoning, conversationID, toolCalls, finalUsage, "stop")
	}
	if err != nil {
		return executorResponse{}, err
	}

	respHeaders := http.Header{"Content-Type": []string{"application/json"}}
	if actualModel != "" {
		respHeaders["X-Gemini-Actual-Model"] = []string{actualModel}
	}
	return executorResponse{
		Payload: payload,
		Headers: respHeaders,
	}, nil
}

func executeStream(req rpcExecutorRequest, cfg pluginConfig) {
	authMetadata := req.AuthMetadata
	streamID := req.StreamID

	protocol := detectProtocol(req.Format, req.SourceFormat, req.Payload)
	chatReq, err := decodeExecutorRequest(protocol, req.Payload, req.Model, cfg.DefaultModel)
	if err != nil {
		pe := asPluginError(err)
		closeReq := streamCloseRequest{
			StreamID:    streamID,
			Error:       pe.Message,
			ErrorDetail: pe.envelopeError(),
		}
		_, _ = callHost(methodHostStreamClose, closeReq)
		return
	}

	ctx := context.Background()
	client, err := getClientForRequest(cfg, authMetadata)
	if err != nil {
		closeReq := streamCloseRequest{
			StreamID: streamID,
			Error:    err.Error(),
			ErrorDetail: &envelopeError{
				Code:       "client_error",
				Message:    err.Error(),
				HTTPStatus: http.StatusInternalServerError,
			},
		}
		_, _ = callHost(methodHostStreamClose, closeReq)
		return
	}

	clientKey := getClientKey(cfg, authMetadata)
	sessionModelKey := normalizeSessionModelKey(chatReq.Model, cfg.DefaultModel)
	var metadata []interface{}
	var matchedIdx int
	var isEmptyRetry bool
	client, clientKey, metadata, matchedIdx, _, isEmptyRetry = resolveSessionAffinity(cfg, &chatReq, client, clientKey, sessionModelKey)

	if client.anonymous {
		client.ensureAnonymousInit(ctx)
	} else if !client.IsHealthy() {
		ctxInit, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := client.Init(ctxInit); err != nil {
			closeReq := streamCloseRequest{
				StreamID: streamID,
				Error:    err.Error(),
				ErrorDetail: &envelopeError{
					Code:              "gemini_web_init_failed",
					Message:           err.Error(),
					Retryable:         true,
					HTTPStatus:        http.StatusBadGateway,
					RetryAfterSeconds: 5,
				},
			}
			_, _ = callHost(methodHostStreamClose, closeReq)
			return
		}
	}

	prompt, staged, err := applyPromptBudgetWithStage(chatReq, matchedIdx, false, cfg.MaxPromptBytes, cfg.MaxPromptAction)
	if err != nil {
		pe := asPluginError(err)
		closeReq := streamCloseRequest{
			StreamID:    streamID,
			Error:       pe.Message,
			ErrorDetail: pe.envelopeError(),
		}
		_, _ = callHost(methodHostStreamClose, closeReq)
		return
	}

	files, err := client.extractImageURLsFromMessages(ctx, chatReq.Messages)
	if err != nil {
		closeReq := streamCloseRequest{
			StreamID: streamID,
			Error:    err.Error(),
			ErrorDetail: &envelopeError{
				Code:       errorCodeRequestScoped,
				Message:    err.Error(),
				HTTPStatus: http.StatusBadRequest,
			},
		}
		_, _ = callHost(methodHostStreamClose, closeReq)
		return
	}

	uploadedFiles, err := client.uploadRequestFiles(ctx, files, client.CookieHeader())
	if err != nil {
		closeReq := streamCloseRequest{
			StreamID: streamID,
			Error:    err.Error(),
			ErrorDetail: &envelopeError{
				Code:       "upload_failed",
				Message:    err.Error(),
				Retryable:  true,
				HTTPStatus: http.StatusBadGateway,
			},
		}
		_, _ = callHost(methodHostStreamClose, closeReq)
		return
	}

	if staged != nil {
		if client.anonymous {
			if fallbackPrompt, fbErr := applyPromptBudget(chatReq, matchedIdx, false, cfg.MaxPromptBytes, "trim"); fbErr == nil {
				prompt = fallbackPrompt
			}
		} else {
			if stagedUploaded, stageErr := client.uploadRequestFiles(ctx, []uploadInput{*staged}, client.CookieHeader()); stageErr == nil {
				uploadedFiles = append(uploadedFiles, stagedUploaded...)
			} else if fallbackPrompt, fbErr := applyPromptBudget(chatReq, matchedIdx, false, cfg.MaxPromptBytes, "trim"); fbErr == nil {
				prompt = fallbackPrompt
			}
		}
	}

	if isEmptyRetry {
		prompt += "\n[Note: The previous attempt for this turn returned an empty response. Please answer the latest message now.]\n"
	}

	var model geminiModel
	var thinkingLevel int
	var temporary bool

	cfgModel := chatReq.Model
	if cfgModel == "" {
		cfgModel = cfg.DefaultModel
	}
	// If the original request payload contains a model with a thinking suffix (e.g., "gemini-auto:high"),
	// prefer it over the decoded chatReq.Model so the suffix reaches resolveGeminiModel / thinking logic.
	if rawPayloadModel := extractModelFromPayload(req.Payload); rawPayloadModel != "" {
		if _, _, hasSuffix := parseModelAndThinkingSuffix(rawPayloadModel); hasSuffix {
			// Strip known prefixes before using as cfgModel
			cfgModel = strings.TrimPrefix(rawPayloadModel, "gemini-web/")
			cfgModel = strings.TrimPrefix(cfgModel, "google/")
			cfgModel = strings.TrimPrefix(cfgModel, "models/")
			cfgModel = strings.TrimSpace(cfgModel)
		}
	}

	var extra map[int]int
	var resolvedModel string
	var modeID int
	var thinkMode int

	if client.anonymous {
		discovered := client.ListModels()
		if len(discovered) > 0 {
			if resolved, dynErr := resolveGeminiModel(cfgModel, discovered); dynErr == nil {
				model = resolved
				_, suffixThink, hasSuffix := parseModelAndThinkingSuffix(cfgModel)
				if hasSuffix {
					thinkingLevel = suffixThink
				} else {
					thinkingLevel = thinkingLevelFromEffort(chatReq.ReasoningEffort)
				}
				if thinkingLevel == 0 {
					thinkingLevel = thinkingLevelFromEffort(cfg.ReasoningEffort)
				}
				if thinkingLevel == 0 {
					thinkingLevel = 4
				}
				temporary = cfg.TemporaryChats || !cfg.SaveHistory
			}
		}
		if model.ID == "" {
			resolvedModel, modeID, thinkMode, extra, err = resolveAnonymousModel(cfgModel, cfg.DefaultModel)
			if err != nil {
				closeReq := streamCloseRequest{
					StreamID: streamID,
					Error:    err.Error(),
					ErrorDetail: &envelopeError{
						Code:       errorCodeModelNotFound,
						Message:    err.Error(),
						HTTPStatus: http.StatusNotFound,
					},
				}
				_, _ = callHost(methodHostStreamClose, closeReq)
				return
			}
			model = geminiModel{
				ModelInfo: ModelInfo{
					ID:                         resolvedModel,
					Object:                     "model",
					OwnedBy:                    "google",
					DisplayName:                resolvedModel,
					Name:                       resolvedModel,
					Description:                resolvedModel,
					SupportedGenerationMethods: []string{"chat-completions"},
					UserDefined:                false,
				},
				ModelID:     resolvedModel,
				ModelNumber: modeID,
			}
			_, _, hasSuffix := parseModelAndThinkingSuffix(cfgModel)
			thinkingLevel = thinkMode
			if !hasSuffix {
				if effortThink := thinkingLevelFromEffort(chatReq.ReasoningEffort); effortThink > 0 {
					thinkingLevel = effortThink
				} else if cfgThink := thinkingLevelFromEffort(cfg.ReasoningEffort); cfgThink > 0 {
					thinkingLevel = cfgThink
				}
			}
			temporary = cfg.TemporaryChats || !cfg.SaveHistory
		}
	} else {
		resolvedModel, err := resolveGeminiModel(cfgModel, client.ListModels())
		if err != nil {
			var mse *ModelSelectionError
			if errors.As(err, &mse) {
				if mse.Unavailable {
					closeReq := streamCloseRequest{
						StreamID: streamID,
						Error:    err.Error(),
						ErrorDetail: &envelopeError{
							Code:              "model_unavailable",
							Message:           err.Error(),
							Retryable:         true,
							HTTPStatus:        http.StatusServiceUnavailable,
							RetryAfterSeconds: 30,
						},
					}
					_, _ = callHost(methodHostStreamClose, closeReq)
					return
				}
				closeReq := streamCloseRequest{
					StreamID: streamID,
					Error:    err.Error(),
					ErrorDetail: &envelopeError{
						Code:       errorCodeModelNotFound,
						Message:    err.Error(),
						HTTPStatus: http.StatusNotFound,
					},
				}
				_, _ = callHost(methodHostStreamClose, closeReq)
				return
			}
			closeReq := streamCloseRequest{
				StreamID: streamID,
				Error:    err.Error(),
				ErrorDetail: &envelopeError{
					Code:       "model_error",
					Message:    err.Error(),
					HTTPStatus: http.StatusInternalServerError,
				},
			}
			_, _ = callHost(methodHostStreamClose, closeReq)
			return
		}
		model = resolvedModel
		// Parse thinking suffix from model name with priority: suffix > ReasoningEffort > config > default(4)
		_, suffixThink, hasSuffix := parseModelAndThinkingSuffix(cfgModel)
		if hasSuffix {
			thinkingLevel = suffixThink
		} else {
			thinkingLevel = thinkingLevelFromEffort(chatReq.ReasoningEffort)
		}
		if thinkingLevel == 0 {
			thinkingLevel = thinkingLevelFromEffort(cfg.ReasoningEffort)
		}
		if thinkingLevel == 0 {
			thinkingLevel = 4
		}
		temporary = cfg.TemporaryChats || !cfg.SaveHistory
	}

	maxRetries := cfg.MaxRetries
	if maxRetries <= 0 {
		maxRetries = 1
	}

	hasTools := len(chatReq.Tools) > 0
	bufferForProtocol := hasTools && protocol != protocolChatCompletions

	var keepaliveInterval time.Duration
	if v := strings.TrimSpace(cfg.StreamKeepaliveInterval); v != "" && v != "0" && v != "0s" {
		if d, err := time.ParseDuration(v); err == nil && d >= 5*time.Second {
			keepaliveInterval = d
		}
	}

	var emitMu sync.Mutex
	var lastEmitNano atomic.Int64
	lastEmitNano.Store(time.Now().UnixNano())
	var initialChunkSent atomic.Bool
	var keepaliveStopped atomic.Bool
	var keepaliveWG sync.WaitGroup
	var keepaliveStop chan struct{}
	var keepaliveStopOnce sync.Once
	stopKeepalive := func() {
		keepaliveStopOnce.Do(func() {
			keepaliveStopped.Store(true)
			if keepaliveStop != nil {
				close(keepaliveStop)
				keepaliveWG.Wait()
			}
		})
	}

	// Single stream ID and created timestamp for the entire stream
	streamIDForChunks := fmt.Sprintf("chatcmpl-%s", generateShortID())
	streamCreated := time.Now().Unix()

	emitStreamPayload := func(payload []byte) {
		emitMu.Lock()
		_, _ = callHostFn(methodHostStreamEmit, streamEmitRequest{
			StreamID: streamID,
			Payload:  payload,
		})
		lastEmitNano.Store(time.Now().UnixNano())
		emitMu.Unlock()
	}

	if protocol == protocolChatCompletions && keepaliveInterval > 0 {
		heartbeatInterval := keepaliveInterval
		if openAIStreamHeartbeatCap > 0 && heartbeatInterval > openAIStreamHeartbeatCap {
			heartbeatInterval = openAIStreamHeartbeatCap
		}
		keepaliveStop = make(chan struct{})
		keepaliveWG.Add(1)
		go func() {
			defer keepaliveWG.Done()
			ticker := time.NewTicker(heartbeatInterval)
			defer ticker.Stop()
			for {
				select {
				case <-keepaliveStop:
					return
				case <-ctx.Done():
					return
				case <-ticker.C:
					if keepaliveStopped.Load() {
						return
					}
					if time.Since(time.Unix(0, lastEmitNano.Load())) < heartbeatInterval {
						continue
					}
					emitMu.Lock()
					if keepaliveStopped.Load() || time.Since(time.Unix(0, lastEmitNano.Load())) < heartbeatInterval {
						emitMu.Unlock()
						continue
					}
					hbChunk, err := buildOpenAIStreamChunk(streamIDForChunks, model.ID, "", "", "", nil, "", false, streamCreated)
					if err == nil {
						_, _ = callHostFn(methodHostStreamEmit, streamEmitRequest{
							StreamID: streamID,
							Payload:  []byte("data: " + string(hbChunk) + "\n\n"),
						})
						lastEmitNano.Store(time.Now().UnixNano())
					}
					emitMu.Unlock()
				}
			}
		}()
	} else if bufferForProtocol && keepaliveInterval > 0 {
		keepaliveStop = make(chan struct{})
		keepaliveWG.Add(1)
		go func() {
			defer keepaliveWG.Done()
			ticker := time.NewTicker(keepaliveInterval)
			defer ticker.Stop()
			for {
				select {
				case <-keepaliveStop:
					return
				case <-ctx.Done():
					return
				case <-ticker.C:
					if keepaliveStopped.Load() || initialChunkSent.Load() {
						return
					}
					emitMu.Lock()
					if keepaliveStopped.Load() || initialChunkSent.Load() {
						emitMu.Unlock()
						return
					}
					_, _ = callHostFn(methodHostStreamEmit, streamEmitRequest{
						StreamID: streamID,
						Payload:  []byte(": keepalive\n\n"),
					})
					lastEmitNano.Store(time.Now().UnixNano())
					emitMu.Unlock()
				}
			}
		}()
	}
	defer stopKeepalive()

	// Buffers for tool calls and content (outside retry loop)
	var contentBuffer strings.Builder
	var reasoningBuffer strings.Builder
	var emittedContent strings.Builder

	var streamText, streamReasoning string
	var finalUsage map[string]int
	var finalCid, finalRid, finalRcid string
	var lastErr error
	var actualModel string
	refreshedSessionOnce := false
	everEmittedDelta := false

	// Incremental streaming state
	streamStarted := false
	emittedAnyDelta := false
	sentInitialRole := false
	streamedReasoning := false
	pendingContent := ""
	toolTagDetected := false
	// Anthropic-specific state
	anthropicBlockIdx := 0
	thinkingStarted := false
	thinkingStopped := false
	textStarted := false
	textBlockIdx := 0
	thinkingBlockIdx := 0

	emitChatRoleIfNeeded := func() {
		if sentInitialRole {
			return
		}
		initialChunk, _ := buildOpenAIStreamChunk(streamIDForChunks, model.ID, "", "", "", nil, "", true, streamCreated)
		emitStreamPayload([]byte("data: " + string(initialChunk) + "\n\n"))
		sentInitialRole = true
		everEmittedDelta = true
		initialChunkSent.Store(true)
	}

	emitChatDelta := func(contentChunkText, reasoningChunkText string) {
		if contentChunkText == "" && reasoningChunkText == "" {
			return
		}
		emitChatRoleIfNeeded()
		chunk, err := buildOpenAIStreamChunk(streamIDForChunks, model.ID, contentChunkText, reasoningChunkText, "", nil, "", false, streamCreated)
		if err != nil {
			return
		}
		emitStreamPayload([]byte("data: " + string(chunk) + "\n\n"))
		emittedAnyDelta = true
		everEmittedDelta = true
		if contentChunkText != "" {
			emittedContent.WriteString(contentChunkText)
		}
		if reasoningChunkText != "" {
			streamedReasoning = true
		}
	}

	for attempt := 1; attempt <= maxRetries; attempt++ {
		if attempt > 1 {
			backoff := time.Duration(1<<uint(attempt-2)) * time.Second
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
				stopKeepalive()
				closeReq := streamCloseRequest{
					StreamID: streamID,
					Error:    ctx.Err().Error(),
					ErrorDetail: &envelopeError{
						Code:       "context_canceled",
						Message:    ctx.Err().Error(),
						HTTPStatus: 499,
					},
				}
				_, _ = callHostFn(methodHostStreamClose, closeReq)
				return
			}
		}

		// Reset buffers for each attempt
		contentBuffer.Reset()
		reasoningBuffer.Reset()
		emittedContent.Reset()
		// Reset incremental state for retry
		streamStarted = false
		emittedAnyDelta = false
		sentInitialRole = false
		streamedReasoning = false
		pendingContent = ""
		toolTagDetected = false
		anthropicBlockIdx = 0
		thinkingStarted = false
		thinkingStopped = false
		textStarted = false
		textBlockIdx = 0
		thinkingBlockIdx = 0

		var streamErr error

		streamText, streamReasoning, _, finalUsage, finalCid, finalRid, finalRcid, actualModel, streamErr = executeGeminiStream(ctx, client, prompt, model, thinkingLevel, metadata, uploadedFiles, temporary, extra, func(contentDelta, reasoningDelta string) {
			if bufferForProtocol {
				contentBuffer.WriteString(contentDelta)
				reasoningBuffer.WriteString(reasoningDelta)
				// Don't emit during tool-call buffering
				return
			}

			if protocol == protocolChatCompletions && hasTools {
				contentBuffer.WriteString(contentDelta)
				reasoningBuffer.WriteString(reasoningDelta)

				if reasoningDelta != "" {
					emitChatDelta("", reasoningDelta)
				}
				if contentDelta != "" && !toolTagDetected {
					pendingContent += contentDelta
					if idx := findToolStreamGuardMarker(pendingContent); idx >= 0 {
						prefix := pendingContent[:idx]
						if prefix != "" {
							emitChatDelta(prefix, "")
						}
						pendingContent = pendingContent[idx:]
						toolTagDetected = true
					} else if emitLen := safeUTF8PrefixLen(pendingContent, toolStreamGuardTailBytes); emitLen > 0 {
						emitChatDelta(pendingContent[:emitLen], "")
						pendingContent = pendingContent[emitLen:]
					}
				}
				return
			}

			// Real-time incremental streaming for non-tool-call paths
			if contentDelta != "" || reasoningDelta != "" {
				emittedAnyDelta = true
				everEmittedDelta = true
			}

			switch protocol {
			case protocolAnthropic:
				if !streamStarted {
					inTok := estimateTokens(prompt)
					emitAnthropicStreamStart(streamID, model.ID, inTok)
					streamStarted = true
					everEmittedDelta = true
					initialChunkSent.Store(true)
				}
				if reasoningDelta != "" {
					if !thinkingStarted {
						emitAnthropicStreamBlockStart(streamID, anthropicBlockIdx, "thinking")
						thinkingBlockIdx = anthropicBlockIdx
						anthropicBlockIdx++
						thinkingStarted = true
					}
					emitAnthropicStreamBlockDelta(streamID, thinkingBlockIdx, "thinking_delta", reasoningDelta)
				}
				if contentDelta != "" {
					if thinkingStarted && !thinkingStopped {
						emitAnthropicStreamBlockStop(streamID, thinkingBlockIdx)
						thinkingStopped = true
					}
					if !textStarted {
						emitAnthropicStreamBlockStart(streamID, anthropicBlockIdx, "text")
						textBlockIdx = anthropicBlockIdx
						anthropicBlockIdx++
						textStarted = true
					}
					emitAnthropicStreamBlockDelta(streamID, textBlockIdx, "text_delta", contentDelta)
				}

			case protocolResponses:
				if !streamStarted {
					emitResponsesStreamStart(streamID, model.ID)
					streamStarted = true
					everEmittedDelta = true
					initialChunkSent.Store(true)
				}
				if contentDelta != "" {
					emitResponsesStreamDelta(streamID, contentDelta)
				}

			case protocolGemini:
				streamStarted = true
				everEmittedDelta = true
				initialChunkSent.Store(true)
				emitGeminiNativeStreamDelta(streamID, contentDelta, reasoningDelta)

			default: // protocolChatCompletions
				emitChatRoleIfNeeded()
				if contentDelta != "" || reasoningDelta != "" {
					emitChatDelta(contentDelta, reasoningDelta)
				}
			}
		})
		if streamErr == nil {
			break
		}

		// Smart BardErrorInfo classification & recovery
		var bardErr *bardError
		if errors.As(streamErr, &bardErr) {
			isAuth, isRateLimit, isTransient := classifyBardError(bardErr)
			if isAuth && !refreshedSessionOnce && !client.anonymous && !everEmittedDelta {
				refreshedSessionOnce = true
				ctxRefresh, cancel := context.WithTimeout(ctx, 30*time.Second)
				refreshErr := client.RefreshSession(ctxRefresh)
				cancel()
				if refreshErr == nil {
					continue // retry once with refreshed session
				}
			}
			if isRateLimit {
				recordQuotaRateLimit(clientKey, model.ID, 0)
				stopKeepalive()
				closeReq := streamCloseRequest{
					StreamID: streamID,
					Error:    bardErr.Error(),
					ErrorDetail: &envelopeError{
						Code:              "gemini_rate_limit",
						Message:           bardErr.Error(),
						Retryable:         true,
						HTTPStatus:        http.StatusTooManyRequests,
						RetryAfterSeconds: 30,
					},
				}
				_, _ = callHost(methodHostStreamClose, closeReq)
				return
			}
			if isTransient && !emittedAnyDelta && !everEmittedDelta {
				// Retry with backoff on transient errors (only if no deltas emitted)
				lastErr = streamErr
				continue
			}
			// Non-retryable bard error or emitted deltas on transient error
			stopKeepalive()
			closeReq := streamCloseRequest{
				StreamID: streamID,
				Error:    bardErr.Error(),
				ErrorDetail: &envelopeError{
					Code:              "gemini_error",
					Message:           bardErr.Error(),
					Retryable:         true,
					HTTPStatus:        http.StatusBadGateway,
					RetryAfterSeconds: 5,
				},
			}
			_, _ = callHost(methodHostStreamClose, closeReq)
			return
		}
		if errors.Is(streamErr, errGeminiErrorReply) {
			lastErr = streamErr
			continue
		}
		var netErr net.Error
		if errors.As(streamErr, &netErr) && netErr.Timeout() {
			lastErr = streamErr
			continue
		}
		if strings.Contains(streamErr.Error(), "status: 401") && !refreshedSessionOnce && !client.anonymous && !everEmittedDelta && !emittedAnyDelta && !streamStarted && !sentInitialRole {
			refreshedSessionOnce = true
			client.mu.Lock()
			client.healthy = false
			client.mu.Unlock()
			ctxInit, cancel := context.WithTimeout(ctx, 30*time.Second)
			initErr := client.Init(ctxInit)
			cancel()
			lastErr = streamErr
			if initErr == nil {
				if attempt == maxRetries {
					attempt--
				}
				continue
			}
			break
		}
		if strings.Contains(streamErr.Error(), "status: 429") || strings.Contains(streamErr.Error(), "status: 502") || strings.Contains(streamErr.Error(), "status: 503") {
			if strings.Contains(streamErr.Error(), "status: 429") {
				recordQuotaRateLimit(clientKey, model.ID, 0)
			}
			// If we already emitted deltas, don't retry (would cause duplicate content)
			if emittedAnyDelta || everEmittedDelta {
				lastErr = streamErr
				break
			}
			lastErr = streamErr
			continue
		}
		lastErr = streamErr
		break
	}

	if lastErr != nil {
		stopKeepalive()
		pe := classifyExecutionError(lastErr)
		closeReq := streamCloseRequest{
			StreamID:    streamID,
			Error:       pe.Message,
			ErrorDetail: pe.envelopeError(),
		}
		_, _ = callHostFn(methodHostStreamClose, closeReq)
		return
	}

	// Handle tool calls in streaming mode
	var toolCalls []openAIToolCall
	bufferedText := streamText
	if strings.TrimSpace(bufferedText) == "" {
		bufferedText = contentBuffer.String()
	}
	finalAssistantContent := bufferedText
	tcMode, _ := parseToolChoice(chatReq.ToolChoice)
	if hasTools && tcMode != "none" {
		var cleanedContent string
		toolCalls, cleanedContent, _ = parseToolCallsWithSchema(bufferedText, chatReq.Tools)
		if len(toolCalls) == 0 {
			if failureReason := diagnoseToolCallFailure(bufferedText, chatReq.Tools); failureReason != "" {
				retryPrompt := buildToolCallRetryPrompt(failureReason, chatReq.Tools)
				var retryMetadata []interface{}
				retryInput := retryPrompt
				if !cfg.TemporaryChats && finalCid != "" {
					retryMetadata = []interface{}{finalCid, finalRid, finalRcid}
				} else {
					retryInput = prompt + bufferedText + "\n<|im_end|>\n<|im_start|>user\n" + retryPrompt + "\n<|im_end|>\n<|im_start|>assistant\n"
				}
				var retryContentBuf strings.Builder
				var retryReasoningBuf strings.Builder
				retryText, retryReasoning, _, retryUsage, retryCid, retryRid, retryRcid, retryActualModel, retryErr := executeGeminiStream(ctx, client, retryInput, model, thinkingLevel, retryMetadata, nil, temporary, extra, func(contentDelta, reasoningDelta string) {
					retryContentBuf.WriteString(contentDelta)
					retryReasoningBuf.WriteString(reasoningDelta)
				})
				if retryErr == nil {
					retryRaw := retryText
					if strings.TrimSpace(retryRaw) == "" {
						retryRaw = retryContentBuf.String()
					}
					if strings.TrimSpace(retryReasoning) == "" {
						retryReasoning = retryReasoningBuf.String()
					}
					if retryCid != "" {
						finalCid, finalRid, finalRcid = retryCid, retryRid, retryRcid
					}
					if retryActualModel != "" {
						actualModel = retryActualModel
					}
					if retryUsage != nil {
						finalUsage = retryUsage
					}
					if retryCalls, retryCleaned, ok := parseToolCallsWithSchema(retryRaw, chatReq.Tools); ok && len(retryCalls) > 0 {
						toolCalls = retryCalls
						if emittedContent.Len() == 0 {
							cleanedContent = retryCleaned
						}
						if !streamedReasoning && strings.TrimSpace(retryReasoning) != "" {
							streamReasoning = retryReasoning
						}
					} else if emittedContent.Len() == 0 && strings.TrimSpace(retryCleaned) != "" && diagnoseToolCallFailure(retryRaw, chatReq.Tools) == "" {
						cleanedContent = retryCleaned
						pendingContent = ""
						if !streamedReasoning && strings.TrimSpace(retryReasoning) != "" {
							streamReasoning = retryReasoning
						}
					}
				}
			}
		}
		if len(toolCalls) > 0 {
			finalAssistantContent = cleanedContent
		} else {
			finalAssistantContent = applyStopSequences(cleanedContent, chatReq.Stop)
		}
	} else {
		finalAssistantContent = applyStopSequences(stripPromptTagHallucinations(finalAssistantContent), chatReq.Stop)
	}
	stopKeepalive()
	finalAssistantContent = stripPromptTagHallucinations(finalAssistantContent)

	finalReasoning := streamReasoning
	if hasTools && strings.TrimSpace(finalReasoning) == "" {
		finalReasoning = reasoningBuffer.String()
	}

	if strings.TrimSpace(finalAssistantContent) == "" && len(toolCalls) == 0 && strings.TrimSpace(finalReasoning) == "" {
		if !cfg.TemporaryChats {
			cid, rid, rcid := finalCid, finalRid, finalRcid
			if cid == "" && len(metadata) >= 3 {
				cid, _ = metadata[0].(string)
				rid, _ = metadata[1].(string)
				rcid, _ = metadata[2].(string)
			}
			if cid != "" {
				storedToolsHash := ""
				if hasTools && tcMode != "none" {
					storedToolsHash = toolsSpecHash(chatReq.Tools)
				}
				storeEmptyRetrySession(clientKey, sessionModelKey, chatReq.Messages, cid, rid, rcid, storedToolsHash)
			}
		}
		pe := emptyResponseError(len(prompt))
		closeReq := streamCloseRequest{
			StreamID:    streamID,
			Error:       pe.Message,
			ErrorDetail: pe.envelopeError(),
		}
		_, _ = callHostFn(methodHostStreamClose, closeReq)
		return
	}

	// Consistent usage estimation: if finalUsage is nil, estimate from prompt/completion
	if finalUsage == nil {
		promptToks := estimateTokens(prompt)
		compToks := estimateTokens(finalAssistantContent + finalReasoning)
		finalUsage = map[string]int{
			"prompt_tokens":     promptToks,
			"completion_tokens": compToks,
			"total_tokens":      promptToks + compToks,
		}
	} else if finalUsage["prompt_tokens"] == 0 && prompt != "" {
		finalUsage["prompt_tokens"] = estimateTokens(prompt)
		finalUsage["total_tokens"] = finalUsage["prompt_tokens"] + finalUsage["completion_tokens"]
	}

	totalTokens := 0
	if finalUsage != nil {
		totalTokens = finalUsage["total_tokens"]
	}
	recordQuotaSuccess(clientKey, model.ID, actualModel, totalTokens)

	conversationID := ""
	if finalCid != "" || finalRid != "" || finalRcid != "" {
		conversationID = fmt.Sprintf("%s|%s|%s", finalCid, finalRid, finalRcid)
	}

	storedContent := finalAssistantContent
	if hasTools && len(toolCalls) > 0 {
		storedContent = ""
	}
	if !cfg.TemporaryChats && finalCid != "" {
		storedToolsHash := ""
		if hasTools && tcMode != "none" {
			storedToolsHash = toolsSpecHash(chatReq.Tools)
		}
		storeAutoSession(clientKey, sessionModelKey, chatReq.Messages, storedContent, toolCalls, finalCid, finalRid, finalRcid, storedToolsHash)
	}

	if protocol == protocolAnthropic {
		if hasTools || !streamStarted {
			emitAnthropicStream(streamID, model.ID, finalAssistantContent, finalReasoning, toolCalls, finalUsage)
		} else {
			if thinkingStarted && !thinkingStopped {
				emitAnthropicStreamBlockStop(streamID, thinkingBlockIdx)
			}
			if textStarted {
				emitAnthropicStreamBlockStop(streamID, textBlockIdx)
			}
			emitAnthropicStreamEnd(streamID, "end_turn", finalUsage["completion_tokens"])
		}
		_, _ = callHost(methodHostStreamClose, streamCloseRequest{StreamID: streamID})
		return
	}
	if protocol == protocolResponses {
		if hasTools || !streamStarted {
			emitResponsesStream(streamID, model.ID, finalAssistantContent, finalReasoning, toolCalls, finalUsage)
		} else {
			emitResponsesStreamEnd(streamID, model.ID, finalAssistantContent, finalReasoning, nil, finalUsage)
		}
		_, _ = callHost(methodHostStreamClose, streamCloseRequest{StreamID: streamID})
		return
	}
	if protocol == protocolGemini {
		if hasTools || !streamStarted {
			emitGeminiNativeStream(streamID, finalAssistantContent, finalReasoning, toolCalls, finalUsage)
		} else {
			emitGeminiNativeStreamEnd(streamID, finalUsage)
		}
		_, _ = callHost(methodHostStreamClose, streamCloseRequest{StreamID: streamID})
		return
	}

	if hasTools {
		if !sentInitialRole {
			initialChunk, _ := buildOpenAIStreamChunk(streamIDForChunks, model.ID, "", "", conversationID, nil, "", true, streamCreated)
			emitStreamPayload([]byte("data: " + string(initialChunk) + "\n\n"))
			sentInitialRole = true
		}

		if len(toolCalls) > 0 {
			// Ensure each tool call carries an explicit index (0, 1, ...)
			for i := range toolCalls {
				if toolCalls[i].Index == nil {
					toolCalls[i].Index = intPtr(i)
				}
			}
			toolChunk, _ := buildOpenAIStreamChunk(streamIDForChunks, model.ID, "", "", conversationID, toolCalls, "tool_calls", false, streamCreated)
			emitStreamPayload([]byte("data: " + string(toolChunk) + "\n\n"))
		} else {
			remainingContent := computeUnemittedContent(emittedContent.String(), finalAssistantContent, pendingContent, chatReq.Stop)
			if remainingContent != "" {
				contentChunk, _ := buildOpenAIStreamChunk(streamIDForChunks, model.ID, remainingContent, "", conversationID, nil, "", false, streamCreated)
				emitStreamPayload([]byte("data: " + string(contentChunk) + "\n\n"))
			}
			if !streamedReasoning && strings.TrimSpace(finalReasoning) != "" {
				reasoningChunk, _ := buildOpenAIStreamChunk(streamIDForChunks, model.ID, "", finalReasoning, conversationID, nil, "", false, streamCreated)
				emitStreamPayload([]byte("data: " + string(reasoningChunk) + "\n\n"))
			}
			// Final chunk with finish_reason: "stop"
			finalChunk, _ := buildOpenAIStreamChunk(streamIDForChunks, model.ID, "", "", conversationID, nil, "stop", false, streamCreated)
			emitStreamPayload([]byte("data: " + string(finalChunk) + "\n\n"))
		}
	} else {
		// For non-tool-call streams: initial chunk and deltas were already emitted during streaming
		// If no delta was ever emitted, send initial role chunk now before final
		if !sentInitialRole {
			initialChunk, _ := buildOpenAIStreamChunk(streamIDForChunks, model.ID, "", "", conversationID, nil, "", true, streamCreated)
			emitStreamPayload([]byte("data: " + string(initialChunk) + "\n\n"))
		}
		// Final chunk with finish_reason: "stop"
		finalChunk, _ := buildOpenAIStreamChunk(streamIDForChunks, model.ID, "", "", conversationID, nil, "stop", false, streamCreated)
		emitStreamPayload([]byte("data: " + string(finalChunk) + "\n\n"))
	}

	// Usage chunk if requested
	if chatReq.StreamOptions.IncludeUsage {
		usageChunk := map[string]any{
			"id":      streamIDForChunks,
			"object":  "chat.completion.chunk",
			"created": streamCreated,
			"model":   model.ID,
			"choices": []any{},
			"usage":   finalUsage,
		}
		if usageBytes, err := json.Marshal(usageChunk); err == nil {
			emitStreamPayload([]byte("data: " + string(usageBytes) + "\n\n"))
		}
	}

	// [DONE] marker
	emitStreamPayload([]byte("data: [DONE]\n\n"))

	_, _ = callHostFn(methodHostStreamClose, streamCloseRequest{
		StreamID: streamID,
	})
}

var (
	callHostFn               = callHost
	openAIStreamHeartbeatCap = 10 * time.Second
)

const toolStreamGuardTailBytes = 32

var toolStreamGuardMarkers = []string{
	"<function_calls",
	"<function_call",
	"<tool_call",
	"```tool_code",
	"```tool_calls",
	"```json",
	`{"tool_calls"`,
	`{"name":`,
	"<|im_end|>",
	"<|im_start|>",
	"[Result]",
}

func indexFoldASCII(s, substr string) int {
	n := len(substr)
	if n == 0 {
		return 0
	}
	if n > len(s) {
		return -1
	}
	for i := 0; i <= len(s)-n; i++ {
		match := true
		for j := 0; j < n; j++ {
			a := s[i+j]
			b := substr[j]
			if a == b {
				continue
			}
			if a >= 'A' && a <= 'Z' {
				a += 'a' - 'A'
			}
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			if a != b {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

func findToolStreamGuardMarker(s string) int {
	earliest := -1
	for _, marker := range toolStreamGuardMarkers {
		if idx := indexFoldASCII(s, marker); idx >= 0 && (earliest < 0 || idx < earliest) {
			earliest = idx
		}
	}
	return earliest
}

func safeUTF8PrefixLen(s string, tailBytes int) int {
	if len(s) <= tailBytes {
		return 0
	}
	split := len(s) - tailBytes
	for split > 0 && !utf8.RuneStart(s[split]) {
		split--
	}
	return split
}

func computeUnemittedContent(emittedStr, finalAssistantContent, pendingContent string, stop json.RawMessage) string {
	if emittedStr == "" {
		return finalAssistantContent
	}
	if strings.HasPrefix(finalAssistantContent, emittedStr) {
		return finalAssistantContent[len(emittedStr):]
	}
	lcp := longestCommonPrefix(emittedStr, finalAssistantContent)
	if lcp >= len(finalAssistantContent) {
		return ""
	}
	if lcp == len(emittedStr) {
		return finalAssistantContent[lcp:]
	}
	if pendingContent != "" {
		return stripPromptTagHallucinations(applyStopSequences(pendingContent, stop))
	}
	return ""
}

func countTokens(req rpcExecutorRequest) int {
	var chatReq chatCompletionRequest
	if err := json.Unmarshal(req.Payload, &chatReq); err != nil {
		return 0
	}
	prompt, err := buildChatPrompt(chatReq)
	if err != nil {
		return 0
	}
	return estimateTokens(prompt)
}

var (
	goFuncs sync.WaitGroup
)

func safeGo(name string, fn func()) {
	goFuncs.Add(1)
	go func() {
		defer goFuncs.Done()
		fn()
	}()
}

func drainClients(timeout time.Duration) {
	done := make(chan struct{})
	go func() {
		goFuncs.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
	}
}
