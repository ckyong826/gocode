# GoCode

A local-first coding harness written in Go. Go 1.23 or newer.

## Installation (release candidates)

Windows amd64 and Linux amd64 packages are produced by the CI packaging job after tests pass. Download the matching archive and its `.sha256` file from the approved run's artifacts, verify its SHA-256, and extract to a folder you control. No public v0.1.0 release is published yet. `gocode --version` prints version and build commit without credentials. The evaluator remains a separate source-built tool; see [evaluation](docs/phase-1d-evaluation.md) and [release readiness](docs/phase-1e-release.md).

## Install from the terminal (planned for the approved release)

GoCode uses a native executable; no Go compiler, Node.js, Docker, administrator rights or package manager is required for ordinary CLI use. Only Windows amd64 and Linux amd64 are supported by these installers. The shell tool requires Bash on Linux or PowerShell on Windows. Docker is needed only for isolated evaluation.

**The commands below are release instructions for v0.1.0 after the maintainer publishes that tag and its matching assets. They will not work before publication.** Inspect the installer source before running it. The explicit version prevents accidentally selecting a different release.

Linux (Bash):

```bash
installer="$(mktemp)"
curl -fsSLo "$installer" https://raw.githubusercontent.com/ckyong826/gocode/v0.1.0/scripts/install.sh && bash "$installer" v0.1.0
rm -f -- "$installer"
export PATH="$HOME/.local/bin:$PATH"
gocode --version
```

Add the PATH export to your shell's startup file if needed. The installer deliberately does not modify shell configuration files. It uses curl, tar, sha256sum, mktemp and flock (util-linux).

Windows (64-bit PowerShell):

```powershell
$installer = Join-Path $env:TEMP "gocode-install.ps1"
Invoke-WebRequest -UseBasicParsing https://raw.githubusercontent.com/ckyong826/gocode/v0.1.0/scripts/install.ps1 -OutFile $installer
& $installer -Version v0.1.0
gocode --version
```

The installer installs to `%LOCALAPPDATA%\GoCode\bin` and adds that directory to the user and current process PATH. If script execution is blocked by your local policy, use the archive installation method instead; do not disable your organization's security policy. Linux installs to `~/.local/bin`.

Both scripts download version-specific release assets, check the published SHA-256, extract only the native executable, verify its version/build identity, and replace the previous executable only after verification. Close GoCode before reinstalling on Windows. Stable installations notify about new stable releases in the interactive TUI (best-effort daily check). Run `gocode update` to explicitly install the latest stable release, or use the versioned installer for a custom installation. Set `GOCODE_NO_UPDATE_CHECK=1` to disable startup checks. Installers use a persistent OS-backed lock file in the install directory; concurrent replacement fails safely. Explicit updates recheck the installed version under the lock and never downgrade it. Pinned manual installs can select an older version intentionally. No automatic replacement or background service. A checksum detects corruption but is not an independent signature or protection against a compromised publisher.

To uninstall, remove the installed executable and optionally its PATH entry. Configuration and sessions remain intact. For manual archive installation or CI candidates, download the corresponding archive/checksum, verify using `sha256sum` on Linux or `Get-FileHash -Algorithm SHA256` on Windows, extract and add its folder to PATH.

## Start an interactive session (Phase 1C)

```powershell
go build -o gocode.exe ./cmd/gocode
$env:GOCODE_PROVIDER = "deepseek"
$env:DEEPSEEK_API_KEY = Read-Host "DeepSeek API key" -MaskInput
.\gocode.exe --cwd .
```

Use PowerShell 7.2+ for masked input. Linux: build with `go build -o gocode ./cmd/gocode` and configure the environment in your shell. DeepSeek defaults to deepseek-flash. OpenAI requires OPENAI_API_KEY and GOCODE_MODEL (or --model). Flags precede a positional prompt.

### Interactive controls

| To | Keys |
| --- | --- |
| Discover a command | Type `/`, select with ↑/↓ and press Tab. Enter completes a partial match or runs an exact command. |
| Mention a workspace path | Type `@`, filter by name and press Tab. A directory opens its children. A file inserts its path into the draft. |
| Send or add a line | Enter sends when idle. Ctrl+J or Alt+Enter inserts a newline. |
| Move within a draft | ↑/↓ moves between wrapped lines. Home/End or Ctrl+A/E moves to line edges. Alt+←/→ moves by word. |
| Recall a prompt | Alt+↑/↓ browses history and preserves the current draft. Ctrl+R searches history. |
| Read earlier output | PgUp/PgDn or the mouse wheel scrolls. ↑/↓ also scrolls at the draft edges. Ctrl+End returns to the latest output. |
| Review tool execution | Ctrl+O or `/details` expands arguments and bounded stdout/stderr. Each call shows its command or path, state and exit code when available. |
| Review an approval | Inspect the arguments and edit preview. Page through long requests, then press Y to allow once or N to deny. |
| Cancel or exit | Esc closes suggestions or cancels a run. Ctrl+C clears an idle draft, interrupts a run or exits with an empty draft. Ctrl+D cancels and exits after cleanup. |

You can compose the next prompt while the agent works and send it once the run finishes. The pixel gopher shows idle, working and approval states, with a compact version for small or monochrome terminals. Streaming Markdown updates on display ticks and rewraps to fit the terminal. Compact tool output shows recent activity, then replaces it with the final result.

Windows uses a Job Object for shell processes and Linux uses a process group. These support cancellation. They provide no security sandbox.

| Command | Action |
| --- | --- |
| /help | Show available commands and keys |
| /new | Start a new local session |
| /resume [ID] | Browse sessions for this workspace, or restore a specific ID |
| /rename NAME | Name the current session for the resume picker |
| /model [name] | Show or change model within the current provider |
| /thinking on/off | Configure DeepSeek thinking mode |
| /details | Toggle expanded tool and reasoning details |
| /permissions [clear] | Show the number of exact-action session approvals, or revoke all of them with `clear` |
| /status | Show session, workspace, model, permission mode and context |
| /exit | Exit while idle |

```powershell
.\gocode.exe --continue
.\gocode.exe --resume SESSION_ID
.\gocode.exe --mode read-only "Explain this repository"
```

A positional prompt uses one-shot mode: no approval input, so default mode denies writes/shell. Interactive default mode asks before write/edit/shell; read-only denies those tools in either mode. Explicit `--mode full-access` permits unsandboxed commands and file changes. Use only in a trusted disposable workspace. Supported provider API-key variables are excluded from shell child environments, but this is not OS-level isolation.

## Configuration and local data

By default GoCode uses the OS user configuration directory + `gocode` (Windows: normally `%APPDATA%\gocode`; Linux: normally `~/.config/gocode`). Set GOCODE_HOME to override. Optional `settings.json`:

```json
{"provider":"deepseek","model":"deepseek-flash","mode":"default","context_bytes":2097152}
```

Flags override environment provider/model defaults, which override settings and built-in defaults. Credentials are environment-only; no key field in settings. Full access must be requested explicitly as a flag. Global `AGENTS.md` in the GoCode config directory, the discovered Git repository-root `AGENTS.md`, and workspace-root `AGENTS.md` are read before every prompt in increasing precedence, without widening tool access. Nested per-file instructions are not discovered.

Sessions are versioned JSONL in `sessions/` under the configuration directory. Complete conversation turns include tool calls/results and reported usage. Interrupted turns are marked, not replayed; inspect the workspace for partial effects. If a process crashes, its lock file may remain; remove it only after confirming no client is using the session. Session files contain raw prompts and tool output: treat them as private, not sanitized diagnostics. Existing Unix session files and directories with group/other permissions are rejected; use private permissions (0600 for files and 0700 for directories). Windows relies on OS directory ACLs. Do not enter secrets.

Context display shows normalized request bytes versus a configurable cap, plus last provider-reported input/output tokens when available. This is not an exact model tokenizer or context-window estimate. Overflow stops before sending the next request; no automatic compaction or history deletion. Use /new to start fresh when necessary.

## Verification

```sh
go mod download
go test ./...
go vet ./...
```

Bubble Tea is pinned; CI downloads verified modules before offline tests. No paid API calls in ordinary CI. Live smoke is explicitly opt-in. See [architecture](docs/architecture.md), [Phase 1B verification](docs/phase-1b-verification.md) and [Phase 1C verification](docs/phase-1c-verification.md).

### Styled transcript and provider reasoning (1C.7)

Launch with `--print-transcript` to print the retained conversation to native terminal scrollback on exit. The output follows the current compact or expanded details setting. You can then select and copy it with the terminal.

In an approval popup, press F to explain a denial. Enter sends your explanation to the model with the denied tool result. Press N for an immediate denial.

For native edit approvals, press S (or 4) on the final review page and Enter to allow an identical edit for this session. The grant matches the tool and exact argument bytes. The native edit still checks the unique old-text match and rechecks file contents before replacing. Whole-file writes and shell commands require fresh approval in default mode. Switching sessions or exiting clears grants.

Press Ctrl+G while idle to edit the draft in your external editor. GoCode uses VISUAL, then EDITOR, then vi on Unix or Notepad on Windows. Set an executable path or a command with simple space-separated arguments (for example, code --wait). Save and close the editor to return. Ctrl+Z restores the previous draft.

Use `/rename NAME` to label the current session. The workspace picker (`/resume`) displays that label on later visits. Unnamed sessions use the first prompt when available.

Press Ctrl+F while idle to find text in the displayed conversation. Ctrl+F again finds an older matching line. Enter jumps to it with your draft intact. Ctrl+End returns to the latest output.

Press Ctrl+R in an idle composer to search prompts from the current session. Type a substring, press Ctrl+R again for an older match, then Enter to edit the result or Esc to return to your draft.

Type `@` at the start of a word to browse workspace paths. Filter by typing letters in order, use ↑/↓ to select, and press Tab to insert a file or open a directory. Completion inserts the path into the draft. GoCode reads file contents only through its normal tools. Ctrl+Z undoes a completion.

The interactive transcript renders assistant Markdown with Glamour, shows a live activity spinner and separates reasoning, answers, tool requests and results. Ctrl+O switches between compact and expanded details. DeepSeek thinking is opt-in (`--thinking` or `/thinking on`); use `--thinking=false` or `/thinking off` to disable it. Completed older non-thinking turns are accepted; a thinking tool response without required reasoning is rejected before executing any tool. Reasoning returned by DeepSeek is saved in local conversation history and sent back in subsequent thinking requests, including tool-call follow-ups. It is never added to metadata-only trace logs. Other providers may not expose reasoning; this adapter does not invent it. Model text is sanitized and renderer output permits styling only, not arbitrary terminal commands.

```powershell
.\gocode.exe --provider deepseek --thinking
```

### Approval-free workspace exploration

The agent can use native `read` (file content), `list` (directory contents), and `search` (literal text matches with file and line numbers) without asking permission. Prefer these tools to `ls`, `Get-ChildItem`, `rg`, `grep` and similar shell commands. Writes, edits and arbitrary shell execution still require approval in default mode. Read-only mode denies mutation and shell. Approval appears above the composer; page through exact arguments, then press `y` to allow, `n` to deny or Esc to cancel. The mascot stays in the top-left header.
