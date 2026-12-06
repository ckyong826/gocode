# GoCode v0.1.0

First public early-stage release of GoCode, a local-first coding harness written in Go. MIT-licensed.

## Highlights

- Streaming OpenAI and DeepSeek adapters; native read, list, search, write, edit and shell tools with explicit permission modes.
- Interactive terminal interface, inline approvals, tool output, Markdown, session resume, command discovery and workspace path completion.
- First-run setup, model and provider selection, masked key entry, OS credential storage or session-only use.
- Workspace instructions via AGENTS.md, request-byte budgets, cancellation and local conversation history.
- Independent, source-built isolated coding evaluator.

## Installation

Windows amd64 and Linux amd64 only. Download the platform archive and matching SHA-256 file, or use the version-pinned native installer documented in README. Archives include GoCode's MIT license and upstream dependency notices. No Go compiler, Node.js or Docker is required for ordinary usage. Run gocode to configure a supported provider and model; API access is separate and may incur charges.

## Limitations

Approved shell commands run with your OS user's authority, without a general security sandbox. OS credential storage is not protection against malicious processes running as the same user. Linux persistent credentials require Secret Service and secret-tool; use session-only or environment credentials on headless systems. Session history is sensitive local data. Cancellation cannot undo completed effects. Context compaction and broader agent extensions are future work.

The automated suite covers deterministic provider behavior, tool permissions, sessions, onboarding, isolated reference grading, dependency scanning and native packaging. Initial live cases were reported successful by the maintainer; the repeated paid baseline and independent rubric evidence are not established. Manual terminal acceptance was deferred. Native credential integration is a release workflow gate. No broad coding-performance or security guarantees.

Checksums detect corruption, not publisher compromise. No unattended binary update service; users explicitly run gocode update.
