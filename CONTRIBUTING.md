# Contributing to cliproxy-gemini-web

Thank you for your interest in contributing! This document provides guidelines for contributing to the project.

## Code of Conduct

Please read and follow our [Code of Conduct](CODE_OF_CONDUCT.md).

## Getting Started

1. Fork the repository
2. Clone your fork: `git clone https://github.com/your-username/cliproxy-gemini-web`
3. Create a branch: `git checkout -b feature/your-feature-name`
4. Make your changes
5. Run tests: `make test`
6. Run linter: `make fmt`
7. Commit your changes: `git commit -m "feat: your feature description"`
8. Push to your fork: `git push origin feature/your-feature-name`
9. Open a Pull Request

## Development Setup

### Prerequisites

- Go 1.23+
- C compiler (gcc/clang) for CGO
- Python 3 for ABI smoke tests

### Building

```bash
make build
```

### Testing

```bash
make test
```

### Linting

```bash
make fmt
```

### ABI Smoke Test

```bash
make smoke
```

## Pull Request Guidelines

- Keep changes focused and atomic
- Write tests for new functionality
- Update documentation as needed
- Follow the existing code style
- Ensure all tests pass
- Run `make fmt` before committing

## Reporting Issues

When reporting issues, please include:

- Go version (`go version`)
- Operating system
- Steps to reproduce
- Expected behavior
- Actual behavior
- Relevant logs or error messages

## License

By contributing, you agree that your contributions will be licensed under the MIT License.