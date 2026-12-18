# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [0.2.0] - 2026-12-18

### Added

- `windows/arm64` release build support via `zig cc` (6 total release platforms)
- `max_prompt_action: stage` option to upload oversized prompts as `prompt_context.txt`
- Dynamic anonymous model discovery and anonymous client initialization guard (`ensureAnonymousInit`)
- Non-CGO build stub (`callhost_stub.go`) and `.gitattributes` LF normalization
- Expanded unit test coverage (`gemini_upload_test.go`, `quota_test.go`, `gemini_client_test.go`, `openai_test.go`, `plugin_test.go`)

### Changed

- Refactored prompt builder to ChatML format with trailing tool protocol and `<function_calls>`/`[Result]` history
- Always include full tool schemas on resumed turns and clarify no tool-call limit in active tools reminder footer
- Updated README with `darwinikii` repository URLs, 6 platforms, and new features
- Scoped CI workflow to `pull_request` and `workflow_dispatch`

### Fixed

- Hardened Gemini Web session/cookie sync, thread-safe cookie rotation (`RotateCookiesSafe`), and jar synchronization
- Fixed `525001261` payload indices and OpenAI tool streaming heartbeat
- Detected Gemini Web `FailureReply` via `payload[31]` metadata flag instead of text prefix heuristic
- Prevented canned error reply chunks from leaking before replacement stream candidates
- Stripped Gemini Web `ElicitationsGroup` and `Elicitation` UI tags from responses

## [0.1.0] - 2026-01-15

### Added

- Initial release of cliproxy-gemini-web plugin
- CLIProxyAPI v6 C-ABI implementation
- OpenAI Chat Completions API compatibility
- True incremental streaming via `host.stream.emit`/`host.stream.close`
- Client-side tool calling via ````tool_calls```` fence format
- Multimodal support (image upload via base64 data URLs and HTTP URLs)
- Configurable thinking levels (low/medium/high) via `reasoning_effort`
- Thread-safe client pool keyed by cookie fingerprint for multi-account support
- Anonymous mode with static MODE_CATEGORY models (8 models)
- Automatic `__Secure-1PSIDTS` rotation via Google's RotateCookies endpoint
- Cookie caching to disk with 0600 permissions
- Management API endpoints:
  - `GET /v0/management/gemini-web/status` - Session health and model counts
  - `GET /v0/management/gemini-web/accounts` - Configured accounts list
  - `POST /v0/management/gemini-web/cookies` - Cookie validation and persistence
- Auth Provider for `type: "gemini-web"` auth files with auto-discovery
- Model name suffix parsing: `@think=N`, `:high`, `:medium`, `:low`, `(high)`, `(medium)`, `(low)`
- `gemini-web/` prefix stripping
- Citation artifact stripping (`[cite: N]`, `[cite_start]`, `?code_reference`, `?code_stdout`)
- Auto-linked URL stripping (`[url](url)`)
- `<ctrl94>`/`<ctrl95>` thinking extraction fallback
- Conversation continuity via `conversation_id` (cid|rid|rcid encoding)
- Response format support (`json_object`, `json_schema`)
- Comprehensive test suite (config, models, stream, client, openai, plugin)
- ABI smoke test script (`scripts/abi_smoke.py`)
- CI/CD workflow (Linux, macOS, Windows)
- Cross-compilation support (Linux, macOS, Windows)
- Zero external Go dependencies (stdlib only)

### Security

- Cookie handling with SHA-256 fingerprinting (no plain text logging)
- HTTPS-only external requests
- SSRF protection on upload URLs
- Input validation on all configuration values
- Safe YAML parsing (no external dependencies)
- Request/response size limits

### Documentation

- README with installation, configuration, and usage guide
- CONTRIBUTING.md with contribution guidelines
- CODE_OF_CONDUCT.md
- SECURITY.md with vulnerability reporting process
- THIRD_PARTY_NOTICES.md with attribution
- LICENSE (MIT)