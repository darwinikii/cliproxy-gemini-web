# Third Party Notices

This project includes or is inspired by the following third-party works:

## gemini-web-to-api (ntthanh2603/gemini-web-to-api)

- **License**: MIT License
- **Repository**: https://github.com/ntthanh2603/gemini-web-to-api
- **Used for**: Reference implementation of Gemini Web API protocol, including:
  - Session initialization flow
  - Model discovery via otAQ7b RPC
  - StreamGenerate incremental parsing
  - Resumable file upload
  - Cookie rotation via Google's RotateCookies endpoint
  - SAPISIDHASH authorization

## gemini-web2api (Sophomoresty/gemini-web2api)

- **License**: MIT License
- **Repository**: https://github.com/Sophomoresty/gemini-web2api
- **Used for**: Reference implementation of anonymous mode models and model name resolution:
  - MODE_CATEGORY enum definitions
  - Model name suffix parsing (@think=N, :high, (high))
  - Thinking level mappings

## cliproxy-antigravity (adeebahmad01/cliproxy-antigravity)

- **License**: MIT License
- **Repository**: https://github.com/adeebahmad01/cliproxy-antigravity
- **Used for**: CLIProxyAPI plugin architecture reference:
  - C-ABI definitions (cliproxy_plugin_init, cliproxyPluginCall, etc.)
  - JSON envelope format (schemaVersion=6)
  - Plugin registration and capabilities
  - Auth provider and management API patterns
  - Executor streaming via host.stream.emit/host.stream.close
  - Configuration YAML parsing

## Go Standard Library

This project uses only the Go standard library (no external dependencies):

- `archive/zip` - Release packaging
- `bytes` - Buffer manipulation
- `compress/gzip` - HTTP response decompression
- `context` - Request cancellation and timeouts
- `crypto/rand` - UUID generation
- `crypto/sha256` - Cookie fingerprinting
- `encoding/base64` - Data URL decoding
- `encoding/hex` - Hash encoding
- `encoding/json` - JSON marshaling/unmarshaling
- `errors` - Error wrapping
- `fmt` - String formatting
- `io` - Stream handling
- `math/rand` - Request ID generation
- `mime` - MIME type detection
- `net` - Network error handling
- `net/http` - HTTP client/server
- `net/http/cookiejar` - Cookie management
- `net/url` - URL parsing
- `os` - File system operations
- `path/filepath` - Path manipulation
- `regexp` - Pattern matching
- `sort` - Model alias sorting
- `strconv` - String conversion
- `strings` - String manipulation
- `sync` - Thread-safe client pool
- `time` - Timeouts and intervals
- `unicode/utf8` - Rune handling

## CLIProxyAPI

This plugin implements the CLIProxyAPI v6 C-ABI specification:

- **Repository**: https://github.com/adeebahmad01/cli-proxy-api
- **License**: MIT License
- **Used for**: Plugin host interface definitions and protocol

---

All third-party works are used under their respective licenses. This project is licensed under the MIT License.