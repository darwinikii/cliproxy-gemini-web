package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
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

	known := false
	if _, ok := anonymousModels[clean]; ok {
		known = true
	} else if _, ok := anonymousModelAliases[clean]; ok {
		known = true
	} else {
		for _, client := range getAllClients() {
			for _, m := range client.ListModels() {
				if strings.EqualFold(m.ID, clean) || strings.EqualFold(m.ModelID, clean) {
					known = true
					break
				}
				for _, alias := range m.Aliases {
					if strings.EqualFold(alias, clean) {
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
		TargetModel: clean,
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
		cfg, err := withAccount(currentConfig(), req.Metadata)
		if err != nil {
			return nil, err
		}
		models, _, ok := loadCatalog(cfg)
		if !ok {
			return nil, pRetryableError("gemini_web_model_discovery_failed", "gemini-web listed no models for the process home", http.StatusServiceUnavailable)
		}
		reconcileAccounts()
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
	clients := getAllClients()
	if len(clients) == 0 {
		client, err := getOrCreateClient(cfg, nil)
		if err != nil {
			return nil, nil, false
		}
		ctx := context.Background()
		if err := client.Init(ctx); err != nil {
			return nil, nil, false
		}
		clients = getAllClients()
	}

	var allModels []ModelInfo
	for _, client := range clients {
		for _, m := range client.ListModels() {
			allModels = append(allModels, ModelInfo{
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
				}{Levels: []string{"low", "medium", "high"}},
			})
		}
	}

	if cfg.AllowAnonymous {
		for name := range anonymousModels {
			allModels = append(allModels, ModelInfo{
				ID:                         providerID + "/" + name,
				Object:                     "model",
				OwnedBy:                    "google",
				DisplayName:                name,
				Name:                       name,
				Description:                name,
				SupportedGenerationMethods: []string{"chat-completions"},
				UserDefined:                false,
				Thinking: struct {
					Levels []string `json:"Levels"`
				}{Levels: []string{"low", "medium", "high"}},
			})
		}
	}

	if len(allModels) == 0 {
		return nil, nil, false
	}
	return allModels, nil, true
}

func reconcileAccounts() {
	// No-op for now; clients are managed by the pool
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
	protocol := normalizeProtocol(req.Format, req.SourceFormat)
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
	var toolsAlreadyDeclared bool
	var isEmptyRetry bool
	client, clientKey, metadata, matchedIdx, toolsAlreadyDeclared, isEmptyRetry = resolveSessionAffinity(cfg, &chatReq, client, clientKey, sessionModelKey)

	// Only initialize if not anonymous and not already healthy
	if !client.anonymous && !client.IsHealthy() {
		ctxInit, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := client.Init(ctxInit); err != nil {
			return executorResponse{}, pRetryableError("gemini_web_init_failed", err.Error(), http.StatusBadGateway)
		}
	}

	prompt, staged, err := applyPromptBudgetWithStage(chatReq, matchedIdx, toolsAlreadyDeclared, cfg.MaxPromptBytes, cfg.MaxPromptAction)
	if err != nil {
		return executorResponse{}, err
	}

	files, err := client.extractImageURLsFromMessages(ctx, chatReq.Messages)
	if err != nil {
		return executorResponse{}, err
	}

	uploadedFiles, err := client.uploadRequestFiles(ctx, files, client.cookieHeader)
	if err != nil {
		return executorResponse{}, err
	}

	if staged != nil {
		if client.anonymous {
			if fallbackPrompt, fbErr := applyPromptBudget(chatReq, matchedIdx, toolsAlreadyDeclared, cfg.MaxPromptBytes, "trim"); fbErr == nil {
				prompt = fallbackPrompt
			}
		} else {
			if stagedUploaded, stageErr := client.uploadRequestFiles(ctx, []uploadInput{*staged}, client.cookieHeader); stageErr == nil {
				uploadedFiles = append(uploadedFiles, stagedUploaded...)
			} else if fallbackPrompt, fbErr := applyPromptBudget(chatReq, matchedIdx, toolsAlreadyDeclared, cfg.MaxPromptBytes, "trim"); fbErr == nil {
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

	var extra map[int]int
	var resolvedModel string
	var modeID int
	var thinkMode int

	if client.anonymous {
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
		thinkingLevel = thinkMode
		temporary = cfg.TemporaryChats || !cfg.SaveHistory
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
		thinkingLevel = thinkingLevelFromEffort(chatReq.ReasoningEffort)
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

	for attempt := 1; attempt <= maxRetries; attempt++ {
		if attempt > 1 {
			backoff := time.Duration(1<<uint(attempt-2)) * time.Second
			select {
			case <-time.After(backoff):
			case <-ctx.Done():
				return executorResponse{}, ctx.Err()
			}
		}

		finalText, finalReasoning, _, finalUsage, finalCid, finalRid, finalRcid, lastErr = executeGeminiNonStream(ctx, client, prompt, model, thinkingLevel, metadata, uploadedFiles, temporary, extra)
		if lastErr == nil {
			break
		}
		var bardErr *bardError
		if errors.As(lastErr, &bardErr) {
			if isRateLimitError(bardErr) {
				recordQuotaRateLimit(clientKey, model.ID, 0)
			}
			return executorResponse{}, pRetryableError("gemini_error", bardErr.Error(), http.StatusBadGateway)
		}
		if errors.Is(lastErr, errGeminiErrorReply) {
			continue
		}
		var netErr net.Error
		if errors.As(lastErr, &netErr) && netErr.Timeout() {
			continue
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
		toolCalls, finalText, _ = parseToolCallsWithSchema(finalText, chatReq.Tools)
	}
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

	totalTokens := 0
	if finalUsage != nil {
		totalTokens = finalUsage["total_tokens"]
	}
	recordQuotaSuccess(clientKey, model.ID, model.ID, totalTokens)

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

	return executorResponse{
		Payload: payload,
		Headers: http.Header{"Content-Type": []string{"application/json"}},
	}, nil
}

func executeStream(req rpcExecutorRequest, cfg pluginConfig) {
	authMetadata := req.AuthMetadata
	streamID := req.StreamID

	protocol := normalizeProtocol(req.Format, req.SourceFormat)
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
	var toolsAlreadyDeclared bool
	var isEmptyRetry bool
	client, clientKey, metadata, matchedIdx, toolsAlreadyDeclared, isEmptyRetry = resolveSessionAffinity(cfg, &chatReq, client, clientKey, sessionModelKey)

	if !client.anonymous && !client.IsHealthy() {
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

	prompt, staged, err := applyPromptBudgetWithStage(chatReq, matchedIdx, toolsAlreadyDeclared, cfg.MaxPromptBytes, cfg.MaxPromptAction)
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

	uploadedFiles, err := client.uploadRequestFiles(ctx, files, client.cookieHeader)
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
			if fallbackPrompt, fbErr := applyPromptBudget(chatReq, matchedIdx, toolsAlreadyDeclared, cfg.MaxPromptBytes, "trim"); fbErr == nil {
				prompt = fallbackPrompt
			}
		} else {
			if stagedUploaded, stageErr := client.uploadRequestFiles(ctx, []uploadInput{*staged}, client.cookieHeader); stageErr == nil {
				uploadedFiles = append(uploadedFiles, stagedUploaded...)
			} else if fallbackPrompt, fbErr := applyPromptBudget(chatReq, matchedIdx, toolsAlreadyDeclared, cfg.MaxPromptBytes, "trim"); fbErr == nil {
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

	var extra map[int]int
	var resolvedModel string
	var modeID int
	var thinkMode int

	if client.anonymous {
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
		thinkingLevel = thinkMode
		temporary = cfg.TemporaryChats || !cfg.SaveHistory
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
		thinkingLevel = thinkingLevelFromEffort(chatReq.ReasoningEffort)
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
	bufferForProtocol := hasTools || protocol != protocolChatCompletions

	var keepaliveInterval time.Duration
	if v := strings.TrimSpace(cfg.StreamKeepaliveInterval); v != "" && v != "0" && v != "0s" {
		if d, err := time.ParseDuration(v); err == nil && d >= 5*time.Second {
			keepaliveInterval = d
		}
	}

	var keepaliveWG sync.WaitGroup
	var keepaliveStop chan struct{}
	var keepaliveStopOnce sync.Once
	stopKeepalive := func() {
		keepaliveStopOnce.Do(func() {
			if keepaliveStop != nil {
				close(keepaliveStop)
				keepaliveWG.Wait()
			}
		})
	}
	if bufferForProtocol && keepaliveInterval > 0 {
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
					_, _ = callHost(methodHostStreamEmit, streamEmitRequest{
						StreamID: streamID,
						Payload:  []byte(": keepalive\n\n"),
					})
				}
			}
		}()
	}
	defer stopKeepalive()

	// Single stream ID and created timestamp for the entire stream
	streamIDForChunks := fmt.Sprintf("chatcmpl-%s", generateShortID())
	streamCreated := time.Now().Unix()

	// Buffers for tool calls and content (outside retry loop)
	var contentBuffer strings.Builder
	var reasoningBuffer strings.Builder

	var streamText, streamReasoning string
	var finalUsage map[string]int
	var finalCid, finalRid, finalRcid string
	var lastErr error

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
				_, _ = callHost(methodHostStreamClose, closeReq)
				return
			}
		}

		// Reset buffers for each attempt
		contentBuffer.Reset()
		reasoningBuffer.Reset()

		var streamErr error

		streamText, streamReasoning, _, finalUsage, finalCid, finalRid, finalRcid, streamErr = executeGeminiStream(ctx, client, prompt, model, thinkingLevel, metadata, uploadedFiles, temporary, extra, func(contentDelta, reasoningDelta string) {
			if bufferForProtocol {
				contentBuffer.WriteString(contentDelta)
				reasoningBuffer.WriteString(reasoningDelta)
				// Don't emit during tool-call or non-chat-completions protocol buffering
				return
			}

			// Emit incremental deltas for non-tool-call streams
			chunk, err := buildOpenAIStreamChunk(streamIDForChunks, model.ID, contentDelta, reasoningDelta, "", nil, "", false, streamCreated)
			if err != nil {
				return
			}
			// Wrap in SSE format
			emitReq := streamEmitRequest{
				StreamID: streamID,
				Payload:  []byte("data: " + string(chunk) + "\n\n"),
			}
			_, _ = callHost(methodHostStreamEmit, emitReq)
		})
		if streamErr == nil {
			break
		}
		var bardErr *bardError
		if errors.As(streamErr, &bardErr) {
			if isRateLimitError(bardErr) {
				recordQuotaRateLimit(clientKey, model.ID, 0)
			}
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
		if strings.Contains(streamErr.Error(), "status: 429") || strings.Contains(streamErr.Error(), "status: 502") || strings.Contains(streamErr.Error(), "status: 503") {
			if strings.Contains(streamErr.Error(), "status: 429") {
				recordQuotaRateLimit(clientKey, model.ID, 0)
			}
			lastErr = streamErr
			continue
		}
		lastErr = streamErr
		break
	}

	stopKeepalive()

	if lastErr != nil {
		pe := classifyExecutionError(lastErr)
		closeReq := streamCloseRequest{
			StreamID:    streamID,
			Error:       pe.Message,
			ErrorDetail: pe.envelopeError(),
		}
		_, _ = callHost(methodHostStreamClose, closeReq)
		return
	}

	// Handle tool calls in streaming mode
	var toolCalls []openAIToolCall
	finalAssistantContent := streamText
	tcMode, _ := parseToolChoice(chatReq.ToolChoice)
	if hasTools && tcMode != "none" {
		var cleanedContent string
		toolCalls, cleanedContent, _ = parseToolCallsWithSchema(contentBuffer.String(), chatReq.Tools)
		if len(toolCalls) > 0 {
			finalAssistantContent = cleanedContent
		} else {
			finalAssistantContent = applyStopSequences(contentBuffer.String(), chatReq.Stop)
		}
	} else {
		finalAssistantContent = applyStopSequences(finalAssistantContent, chatReq.Stop)
	}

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
		_, _ = callHost(methodHostStreamClose, closeReq)
		return
	}

	totalTokens := 0
	if finalUsage != nil {
		totalTokens = finalUsage["total_tokens"]
	}
	recordQuotaSuccess(clientKey, model.ID, model.ID, totalTokens)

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
		emitAnthropicStream(streamID, model.ID, finalAssistantContent, finalReasoning, toolCalls, finalUsage)
		_, _ = callHost(methodHostStreamClose, streamCloseRequest{StreamID: streamID})
		return
	}
	if protocol == protocolResponses {
		emitResponsesStream(streamID, model.ID, finalAssistantContent, finalReasoning, toolCalls, finalUsage)
		_, _ = callHost(methodHostStreamClose, streamCloseRequest{StreamID: streamID})
		return
	}
	if protocol == protocolGemini {
		emitGeminiNativeStream(streamID, finalAssistantContent, finalReasoning, toolCalls, finalUsage)
		_, _ = callHost(methodHostStreamClose, streamCloseRequest{StreamID: streamID})
		return
	}

	if hasTools {
		// For tool calls: emit initial role delta, then tool_calls chunk with finish_reason: "tool_calls"
		initialChunk, _ := buildOpenAIStreamChunk(streamIDForChunks, model.ID, "", "", conversationID, nil, "", true, streamCreated)
		emitReq := streamEmitRequest{
			StreamID: streamID,
			Payload:  []byte("data: " + string(initialChunk) + "\n\n"),
		}
		_, _ = callHost(methodHostStreamEmit, emitReq)

		if len(toolCalls) > 0 {
			toolChunk, _ := buildOpenAIStreamChunk(streamIDForChunks, model.ID, "", "", conversationID, toolCalls, "tool_calls", false, streamCreated)
			emitReq := streamEmitRequest{
				StreamID: streamID,
				Payload:  []byte("data: " + string(toolChunk) + "\n\n"),
			}
			_, _ = callHost(methodHostStreamEmit, emitReq)
		} else {
			// No tool calls found - emit buffered content
			if contentBuffer.Len() > 0 {
				contentChunk, _ := buildOpenAIStreamChunk(streamIDForChunks, model.ID, contentBuffer.String(), "", conversationID, nil, "", false, streamCreated)
				emitReq := streamEmitRequest{
					StreamID: streamID,
					Payload:  []byte("data: " + string(contentChunk) + "\n\n"),
				}
				_, _ = callHost(methodHostStreamEmit, emitReq)
			}
			// Final chunk with finish_reason: "stop"
			finalChunk, _ := buildOpenAIStreamChunk(streamIDForChunks, model.ID, "", "", conversationID, nil, "stop", false, streamCreated)
			emitReq = streamEmitRequest{
				StreamID: streamID,
				Payload:  []byte("data: " + string(finalChunk) + "\n\n"),
			}
			_, _ = callHost(methodHostStreamEmit, emitReq)
		}
	} else {
		// For non-tool-call streams: initial chunk and deltas were already emitted during streaming
		// Just emit final chunk with finish_reason: "stop"
		finalChunk, _ := buildOpenAIStreamChunk(streamIDForChunks, model.ID, "", "", conversationID, nil, "stop", false, streamCreated)
		emitReq := streamEmitRequest{
			StreamID: streamID,
			Payload:  []byte("data: " + string(finalChunk) + "\n\n"),
		}
		_, _ = callHost(methodHostStreamEmit, emitReq)
	}

	// Usage chunk if requested
	if chatReq.StreamOptions.IncludeUsage {
		usageChunk := map[string]any{
			"id":      fmt.Sprintf("chatcmpl-%s", generateShortID()),
			"object":  "chat.completion.chunk",
			"created": time.Now().Unix(),
			"model":   model.ID,
			"choices": []any{},
			"usage":   finalUsage,
		}
		if usageBytes, err := json.Marshal(usageChunk); err == nil {
			emitReq := streamEmitRequest{
				StreamID: streamID,
				Payload:  []byte("data: " + string(usageBytes) + "\n\n"),
			}
			_, _ = callHost(methodHostStreamEmit, emitReq)
		}
	}

	// [DONE] marker
	doneReq := streamEmitRequest{
		StreamID: streamID,
		Payload:  []byte("data: [DONE]\n\n"),
	}
	_, _ = callHost(methodHostStreamEmit, doneReq)

	closeReq := streamCloseRequest{
		StreamID: streamID,
	}
	_, _ = callHost(methodHostStreamClose, closeReq)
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
