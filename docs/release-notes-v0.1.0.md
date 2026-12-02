# GoCode v0.1.0 — draft release notes

Status: release candidate only. No release tag or public release is authorized by this document.

## Included

- Synchronous agent engine with OpenAI-compatible and DeepSeek streaming.
- Native read, write, edit and shell tools with explicit permission modes.
- Interactive TUI, approval prompts, Markdown, optional provider-exposed thinking, cancellation and local sessions.
- Workspace guidance via AGENTS.md and normalized request byte budgets.
- Separate source-built evaluation CLI with independent grading and opt-in isolated Linux benchmarking.

## Distribution

Initial supported packages: Windows amd64 ZIP and Linux amd64 tar.gz. Each candidate archive contains the native CLI, README and these notes, plus a separate SHA-256 checksum. The evaluator is built from source separately, not shipped in the interactive binary. Version-specific Linux Bash and Windows PowerShell installers verify the release archive checksum and install the executable per user. Stable-release update notifications and explicit `gocode update` reuse the native installers; no unattended replacement. Publication requires an approved project license and applicable third-party notices.

## Known limitations

Normal shell execution is unsandboxed and runs with the user's OS authority. Cancellation cannot undo completed changes. Sessions are sensitive local data, not encrypted. Terminal input now supports slash-command completion, multiline navigation and a workspace session picker. Compact tool history shows commands/paths, status and bounded output; Ctrl+O expands details. Real terminal rendering and usability still require manual verification, including Windows and narrow terminals. Context measurement is not exact tokenization. Docker evaluation is limited to trusted disposable Linux environments and is not a hostile-code security service.

Actual live model baseline, credentialed thinking-mode/manual terminal verification, vulnerability review and final release approval remain release gates. Reference controls validate the grader, not model capability. No performance or security guarantee is claimed.
