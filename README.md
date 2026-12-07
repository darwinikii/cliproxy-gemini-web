# cliproxy-gemini-web

CLIProxyAPI dynamic-library plugin for **Gemini Web** (gemini.google.com). Implements the full CLIProxyAPI v6 C-ABI with Chrome TLS/HTTP2 fingerprint emulation, multi-protocol support, real quota tracking, and session affinity.

## Features

- **Multi-Protocol Support** - Compatible with OpenAI Chat Completions (`/v1/chat/completions`), Anthropic Messages (`/v1/messages`), OpenAI Responses (`/v1/responses`), and Google Gemini Native formats
- **Chrome TLS/HTTP2 Emulation** - uTLS `HelloChrome_Auto` + HTTP/2 fingerprint transport with HTTP/SOCKS5 proxy support
- **Streaming & Keepalive** - True incremental streaming via `host.stream.emit`/`host.stream.close` with configurable SSE `: keepalive` for buffered tool turns
- **Client-Side Tool Calling** - Anthropic `<function_calls>` / `<invoke>` / `<parameter>` protocol with strict JSON schema validation (plus `[Call:...]` and JSON fence fallbacks)
- **Session Affinity & Recovery** - Per-session tool-schema declaration hashing, dual TTLs (agent vs. one-shot), empty-response retry recovery, and smart middle-message prompt trimming (`max_prompt_action: trim`)
- **Real Quota Tracking** - `jSf9Qc` `batchexecute` RPC and `/usage` HTML fallback for 5-hour & weekly quota windows
- **Multimodal** - Image upload (base64 data URLs and HTTP URLs) plus generated image URL extraction
- **Thinking/Reasoning** - Configurable thinking levels (low/medium/high) via `reasoning_effort`
- **Multi-Account & Management UI** - Thread-safe client pool with CPA-native accounts panel, cookie rotation (`__Secure-1PSIDTS`), and `gemini-web-status` CLI flag

## Installation

### Pre-built Binaries

Download the latest release for your platform (`linux/amd64`, `linux/arm64`, `darwin/amd64`, `darwin/arm64`, `windows/amd64`, `windows/arm64`) from [GitHub Releases](https://github.com/darwinikii/cliproxy-gemini-web/releases).

### Build from Source

Requires Go 1.23+ and a C compiler (gcc/clang):

```bash
git clone https://github.com/darwinikii/cliproxy-gemini-web
cd cliproxy-gemini-web
make build
# Produces cliproxy-gemini-web.so (Linux), .dylib (macOS), or .dll (Windows)
```

### Cross-compilation

```bash
# Linux
make package GOOS=linux GOARCH=amd64

# macOS
make package GOOS=darwin GOARCH=arm64

# Windows
make package GOOS=windows GOARCH=amd64
```

## Configuration

Add to your CLIProxyAPI `config.yaml`:

```yaml
plugins:
  configs:
    cliproxy-gemini-web:
      # Full browser Cookie header from gemini.google.com (recommended)
      cookies: "__Secure-1PSID=...; __Secure-1PSIDTS=...; ..."

      # Alternative: individual cookies
      secure_1psid: "your-__Secure-1PSID-value"
      secure_1psidts: "your-__Secure-1PSIDTS-value"

      # Google multi-login account slot (e.g., "2" for /u/2/)
      auth_user: ""

      # Allow unauthenticated requests using static models
      allow_anonymous: false

      # Use stateless/incognito chats (inner[45] = 1)
      temporary_chats: false

      # Cookie rotation interval (minutes, min 10)
      refresh_interval_minutes: 1440

      # Max retry attempts on transient errors
      max_retries: 3

      # Timeout before answer starts (0s disables)
      first_response_timeout: "180s"

      # Timeout after answer starts (0s disables)
      stream_idle_timeout: "60s"

      # Overall HTTP request timeout
      request_timeout: "5m"

      # Optional HTTP/HTTPS proxy
      proxy: ""

      # Fallback model ID
      default_model: "gemini-auto"

      # Default thinking level (low, medium, high)
      reasoning_effort: ""

      # Fallback build label for anonymous mode
      gemini_bl: "boq_assistant-bard-web-server_20260716.08_p0"

      # Optional directory to cache rotated cookies and sessions
      cookie_cache_dir: ""

      # Prompt size budget in bytes (0 disables) and action ("stage", "trim", or "error")
      max_prompt_bytes: 180000
      max_prompt_action: "stage"

      # SSE keepalive interval during buffered tool-call streams ("0s" disables)
      stream_keepalive_interval: "15s"

      # Session cache TTLs and capacity
      session_idle_ttl: "6h"
      session_oneshot_ttl: "30m"
      session_cache_size: 512
```

### Cookie Extraction

1. Open <https://gemini.google.com> in your browser
2. Open DevTools (F12) → Network tab
3. Refresh the page
4. Click on any request to `gemini.google.com`
5. Copy the **Cookie** request header value
6. Paste into `cookies` config field

Alternatively, copy just `__Secure-1PSID` and `__Secure-1PSIDTS` cookies.

### Multi-Account Setup

CLIProxyAPI automatically discovers `type: "gemini-web"` auth files in its `auth-dir`. Each file represents one Gemini account:

```json
{
  "type": "gemini-web",
  "email": "user@gmail.com",
  "label": "Personal",
  "disabled": false,
  "anonymous": false,
  "auth_user": "2",
  "proxy": "http://proxy:8080",
  "secure_1psid": "...",
  "secure_1psidts": "...",
  "cookies": "__Secure-1PSID=...; __Secure-1PSIDTS=...; ..."
}
```

On plugin registration, if `auth-dir` exists and no `gemini-web` auth file is found, a default `gemini-web-default.json` is created from plugin config.

## Anonymous Mode

When `allow_anonymous: true` (or no cookies provided), the plugin exposes static models from `gemini-web2api`:

| Model ID | Mode | Think | Description |
|----------|------|-------|-------------|
| `gemini-3.7-flash` | 1 (FAST) | 4 | Latest all-around model |
| `gemini-3.6-flash` | 1 (FAST) | 4 | All-around model |
| `gemini-3.5-flash` | 1 (FAST) | 4 | Alias for 3.6-flash |
| `gemini-3.5-flash-thinking` | 2 (THINKING) | 0 | Deep thinking mode |
| `gemini-3.1-pro` | 3 (PRO) | 4 | Pro model |
| `gemini-auto` | 4 (AUTO) | 4 | Auto model selection |
| `gemini-3.5-flash-thinking-lite` | 5 (FAST_DYNAMIC_THINKING) | 0 | Dynamic thinking |
| `gemini-flash-lite` | 6 (FLASH_LITE) | 4 | Lightweight fast model |

### Model Name Suffixes

- `@think=N` - Override thinking level (0-4)
- `:low` / `:medium` / `:high` - Thinking level shortcuts
- `(low)` / `(medium)` / `(high)` - Alternative syntax
- `gemini-web/` prefix - Stripped automatically

Examples:
- `gemini-3.5-flash@think=2`
- `gemini-auto:high`
- `gemini-web/gemini-3.5-flash-thinking(low)`

## Management API

### GET `/v0/management/gemini-web/status`

Returns health status, cookie fingerprints, and model counts for all active sessions.

```json
{
  "provider": "gemini-web",
  "accounts": [
    {
      "key": "cookie:abc123",
      "healthy": true,
      "anonymous": false,
      "cookie_fingerprint": "sha256:abc123...",
      "models": ["gemini-web/gemini-1.5-pro", "gemini-web/gemini-1.5-flash"],
      "model_count": 2,
      "updated_at": "2026-01-15T10:30:00Z"
    }
  ],
  "auth_dir": "/home/user/.cli-proxy-api",
  "timestamp": "2026-01-15T10:30:00Z"
}
```

### GET `/v0/management/gemini-web/accounts`

Lists configured `gemini-web` auth files with their status.

```json
{
  "provider": "gemini-web",
  "accounts": [
    {
      "file": "gemini-web-default.json",
      "email": "user@gmail.com",
      "label": "Personal",
      "disabled": false,
      "anonymous": false,
      "auth_user": "2",
      "proxy": "",
      "cookie_fingerprint": "sha256:abc123...",
      "has_cookies": true
    }
  ],
  "auth_dir": "/home/user/.cli-proxy-api"
}
```

### POST `/v0/management/gemini-web/cookies`

Validates new cookies against Google and persists them.

```json
{
  "cookies": "__Secure-1PSID=new...; __Secure-1PSIDTS=new...; ...",
  "account": "gemini-web-default.json",
  "auth_user": "2"
}
```

Response:
```json
{
  "success": true,
  "message": "Cookies updated and validated successfully",
  "file": "gemini-web-default.json",
  "models": [...]
}
```

## OpenAI API Compatibility

### Chat Completions

```bash
curl -X POST http://localhost:8080/v1/chat/completions \
  -H "Content-Type: application/json" \
  -d '{
    "model": "gemini-web/gemini-auto",
    "messages": [
      {"role": "system", "content": "You are a helpful assistant"},
      {"role": "user", "content": "Explain quantum computing"}
    ],
    "reasoning_effort": "high",
    "stream": true
  }'
```

### Tool Calling

```json
{
  "model": "gemini-web/gemini-auto",
  "messages": [{"role": "user", "content": "What's the weather in NYC?"}],
  "tools": [
    {
      "type": "function",
      "function": {
        "name": "get_weather",
        "parameters": {
          "type": "object",
          "properties": {
            "location": {"type": "string"}
          },
          "required": ["location"]
        }
      }
    }
  ],
  "tool_choice": "auto"
}
```

Response includes `tool_calls` array with `finish_reason: "tool_calls"`.

### Multimodal (Images)

```json
{
  "model": "gemini-web/gemini-auto",
  "messages": [
    {
      "role": "user",
      "content": [
        {"type": "text", "text": "Describe this image"},
        {"type": "image_url", "image_url": {"url": "https://example.com/image.png"}}
      ]
    }
  ]
}
```

Supports both HTTP(S) URLs and `data:<mime>;base64,...` data URLs.

### Response Format

```json
{
  "model": "gemini-web/gemini-auto",
  "messages": [{"role": "user", "content": "Output JSON only"}],
  "response_format": {"type": "json_object"}
}
```

### Conversation Continuity

Pass `conversation_id` from previous response to continue a Gemini Web conversation:

```json
{
  "model": "gemini-web/gemini-auto",
  "messages": [
    {"role": "user", "content": "Hello"},
    {"role": "assistant", "content": "Hi there!"},
    {"role": "user", "content": "What's my name?"}
  ],
  "conversation_id": "cid123|rid456|rcid789"
}
```

## Architecture

```
┌─────────────────────────────────────────────────────────────┐
│                    CLIProxyAPI Host                         │
├─────────────────────────────────────────────────────────────┤
│  plugin.register  │  model.register  │  executor.execute   │
│  plugin.reconfigure│ model.for_auth  │  executor.execute_stream│
│  auth.parse       │  auth.refresh   │  executor.count_tokens │
│  management.register│management.handle│                     │
└──────────────────────────┬──────────────────────────────────┘
                           │ C-ABI (cliproxy_plugin_*)
                           ▼
┌─────────────────────────────────────────────────────────────┐
│              cliproxy-gemini-web Plugin                     │
├─────────────────────────────────────────────────────────────┤
│  plugin.go      │  config.go     │  gemini_client.go       │
│  gemini_models.go│ gemini_stream.go│ gemini_upload.go      │
│  openai.go      │  auth_management.go                    │
└──────────────────────────┬──────────────────────────────────┘
                           │ HTTP/HTTPS
                           ▼
┌─────────────────────────────────────────────────────────────┐
│                    Gemini Web (Google)                      │
│  • gemini.google.com (session init)                         │
│  • batchexecute (model discovery)                           │
│  • StreamGenerate (chat streaming)                          │
│  • content-push.googleapis.com (file upload)                │
│  • accounts.google.com (cookie rotation)                    │
└─────────────────────────────────────────────────────────────┘
```

### Key Components

- **main.go** - C-ABI entry points (`cliproxy_plugin_init`, `cliproxyPluginCall`, etc.)
- **plugin.go** - Method dispatch, plugin registration, capabilities
- **config.go** - YAML config parsing, defaults, validation
- **gemini_client.go** - Thread-safe client pool, session management, cookie rotation
- **gemini_models.go** - Model discovery (`otAQ7b` RPC), resolution, anonymous models
- **gemini_stream.go** - Incremental frame parsing (`wrb.fr`), reasoning extraction, citation stripping
- **gemini_upload.go** - Resumable upload to `content-push.googleapis.com`
- **openai.go** - OpenAI chat completions encoding/decoding, tool calls, SSE formatting
- **auth_management.go** - Auth provider (`auth.parse`, `auth.refresh`), Management API

## Testing

```bash
# Run all tests
make test

# Run specific test
go test -v -run TestAnonymousModels

# Run with race detector
CGO_ENABLED=1 go test -race ./...
```

### Test Coverage

- `config_test.go` - YAML parsing, defaults, validation, auth-dir extraction
- `gemini_models_test.go` - Model discovery parsing, capacity calculation, resolution, thinking levels, suffixes
- `gemini_stream_test.go` - Frame parsing, BardErrorInfo, canned error replies, reasoning labels, citation stripping
- `gemini_client_test.go` - Mock HTTP server testing Init, RotateCookies, UpdateCookies, upload, anonymous mode
- `openai_test.go` - Prompt building, multimodal, tool_calls parsing, response_format, SSE chunks, token estimation
- `plugin_test.go` - handleMethod tests for all CLIProxyAPI methods

## ABI Smoke Test

```bash
make smoke
# Or manually:
python3 scripts/abi_smoke.py ./cliproxy-gemini-web.so
```

Verifies:
- Plugin initialization and ABI version
- Registration metadata and capabilities
- Model registration and auth-model discovery
- Executor execution (non-streaming)
- Request-scoped error handling
- Management API routes
- Auth provider parsing

## Requirements

- Go 1.23+
- C compiler (gcc/clang) for CGO
- Linux/macOS/Windows

## License

MIT License - see [LICENSE](LICENSE) for details.

## Credits

Based on:
- [ntthanh2603/gemini-web-to-api](https://github.com/ntthanh2603/gemini-web-to-api) - Go Gemini Web implementation
- [Sophomoresty/gemini-web2api](https://github.com/Sophomoresty/gemini-web2api) - Python Gemini Web reference
- [adeebahmad01/cliproxy-antigravity](https://github.com/adeebahmad01/cliproxy-antigravity) - CLIProxyAPI plugin reference