# Security Policy

## Supported Versions

| Version | Supported          |
| ------- | ------------------ |
| 0.1.x   | :white_check_mark: |

## Reporting a Vulnerability

We take security vulnerabilities seriously. If you discover a security vulnerability, please report it responsibly:

1. **Do not** create a public GitHub issue for the vulnerability
2. Email the details to [ddevr@example.com] with:
   - Description of the vulnerability
   - Steps to reproduce
   - Potential impact
   - Any suggested fixes

We will acknowledge receipt within 48 hours and provide a timeline for a fix.

## Security Considerations

### Cookie Handling

- Cookies are stored in memory and optionally cached to disk with 0600 permissions
- Cookie rotation uses Google's official RotateCookies endpoint
- Cookies are never logged in plain text (only SHA-256 fingerprints)

### Network Security

- All external requests use HTTPS
- Proxy support respects environment variables
- SSRF protection on upload URLs (validates host against Google domains)

### Input Validation

- All configuration values are validated on parse
- YAML parsing is done with a custom safe parser (no external dependencies)
- HTTP request/response sizes are limited

### Build Security

- CGO is required for the C-ABI plugin interface
- Build uses `-trimpath` for reproducible builds
- Release builds use `-s -w` to strip debug info

## Disclosure Timeline

- Day 0: Vulnerability reported
- Day 1-2: Acknowledgment and initial assessment
- Day 7: Preliminary fix or mitigation available
- Day 30: Full fix released (or earlier for critical issues)
- Day 60: Public disclosure (coordinated with reporter)

## Contact

For security concerns, contact: [ddevr@example.com]