# GoCode

A local-first coding harness written in Go. Go 1.23 or newer.

## Quick start (Phase 1C.1)

Build and run a one-shot prompt against an existing workspace:

```powershell
go build -o gocode.exe ./cmd/gocode
$env:GOCODE_PROVIDER = "deepseek"
$env:DEEPSEEK_API_KEY = Read-Host "DeepSeek API key" -MaskInput
.\gocode.exe --cwd . --mode read-only "Explain this repository"
```

Use PowerShell 7.2+ for masked input. Linux: build with `go build -o gocode ./cmd/gocode` and set environment variables in your shell. DeepSeek defaults to deepseek-flash; OpenAI requires OPENAI_API_KEY and GOCODE_MODEL. Flags must precede the prompt; `--provider` and `--model` override their environment defaults. `--help` requires no credentials.

Default and read-only modes do not permit mutations or shell commands in this one-shot client. Interactive per-call approvals arrive in the next increments. `--mode full-access` is explicit opt-in to unsandboxed shell commands and file changes; use only in a trusted disposable workspace. The client excludes supported provider key variables from shell child environments, not other secrets or OS-user resources. Model text and tool status are streamed to the terminal; Ctrl+C cancels the run.

This is not the interactive TUI yet. No session persistence, instruction discovery, compaction or slash commands are implemented in 1C.1.

See [architecture](docs/architecture.md) and [Phase 1B verification](docs/phase-1b-verification.md).

```sh
go test ./...
go vet ./...
```

Tests use local fixtures and fake HTTP; credentialed live smoke is explicitly opt-in.
