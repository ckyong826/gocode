# GoCode
<img width="1672" height="941" alt="Chibi Hamster POC Tech Cover" src="https://github.com/user-attachments/assets/b67ab8c0-33e8-4d19-8e44-8481bc54f5b4" />

A local-first coding harness written in Go. Go 1.26 or newer.

[Preview the GoCode launch film](https://github.com/ckyong826/product-motion-director#gocode-launch-film) · [Download the 30-second MP4](https://raw.githubusercontent.com/ckyong826/product-motion-director/main/media/gocode.mp4)

## Installing GoCode

GoCode is a single program you download and run. You do not need Go, Node.js, Docker, a package manager or administrator rights to use the normal command line. Docker is only needed for isolated evaluation.

Supported systems: **Windows 64-bit** and **Linux 64-bit**. The `shell` tool needs PowerShell on Windows and Bash on Linux.

> Download the verified binaries from the [v0.1.0 release page](https://github.com/ckyong826/gocode/releases/tag/v0.1.0) once published. GoCode is MIT-licensed; binary archives contain upstream dependency notices. The evaluator (`cmd/eval`) is built separately from source.

### Quick install (one line)

Linux (Bash):

```bash
installer="$(mktemp)" && curl -fsSLo "$installer" https://raw.githubusercontent.com/ckyong826/gocode/v0.1.0/scripts/install.sh && bash "$installer" v0.1.0 && rm -f -- "$installer" && export PATH="$HOME/.local/bin:$PATH"
```

Windows (PowerShell):

```powershell
$installer = Join-Path $env:TEMP "gocode-install.ps1"; Invoke-WebRequest -ErrorAction Stop -UseBasicParsing https://raw.githubusercontent.com/ckyong826/gocode/v0.1.0/scripts/install.ps1 -OutFile $installer; if ($?) { & $installer -Version v0.1.0 }
```

Inspect the version-pinned installer source before executing it. Run `gocode --version` and then `gocode` to start setup. If the release has not appeared yet, use the source-build instructions.

### Step 1 — Install (Linux)

Open a terminal and run these lines one at a time:

```bash
installer="$(mktemp)"
curl -fsSLo "$installer" https://raw.githubusercontent.com/ckyong826/gocode/v0.1.0/scripts/install.sh && bash "$installer" v0.1.0
rm -f -- "$installer"
export PATH="$HOME/.local/bin:$PATH"
gocode --version
```

What each line does:

1. `installer="$(mktemp)"` makes a temporary file name for the installer.
2. The `curl` line downloads the installer for exactly version `v0.1.0` and runs it. The installer then fetches the release archive, checks its SHA-256, and installs the program to `~/.local/bin`.
3. `rm -f -- "$installer"` deletes the temporary installer.
4. `export PATH=...` makes the new command available in this shell, and `gocode --version` proves the install works.

The installer does not edit your shell startup files. To use `gocode` in new terminals, add `export PATH="$HOME/.local/bin:$PATH"` to `~/.bashrc` or `~/.zshrc`. It needs `curl`, `tar`, `sha256sum`, `mktemp` and `flock` (from util-linux).

Want to read the code before running it? Open `scripts/install.sh` in the repository — it is the same file that URL downloads.

### Step 1 — Install (Windows, 64-bit PowerShell)

Open PowerShell and run:

```powershell
$installer = Join-Path $env:TEMP "gocode-install.ps1"
Invoke-WebRequest -UseBasicParsing https://raw.githubusercontent.com/ckyong826/gocode/v0.1.0/scripts/install.ps1 -OutFile $installer
& $installer -Version v0.1.0
gocode --version
```

The first two lines download the installer for exactly `v0.1.0` into your temp folder. The third line runs it. The fourth checks that the command works. GoCode installs to `%LOCALAPPDATA%\GoCode\bin`, and that folder is added to your user and current-session PATH. If your organisation blocks PowerShell scripts, use the manual archive method below — do not disable the security policy.

On Windows, close GoCode before reinstalling, because Windows locks a running program.

### Step 2 — First run

Open a terminal in your project and run `gocode`. On first launch without a usable configuration, GoCode opens a setup wizard: select OpenAI or DeepSeek, enter a model ID and masked API key (or reuse an existing key), then choose OS credential storage or session-only use. Setup makes no model request. Use `gocode setup` to reconfigure and start a new session later.

Windows uses Credential Manager. Linux persistent credentials require an available Secret Service keyring and the `secret-tool` command (e.g. libsecret-tools); headless Linux/WSL may not have one. Choose session-only use or environment credentials when secure storage is unavailable. No plaintext key is saved. One-shot, CI (nonempty CI environment variable), headless or redirected runs use environment variables; they do not start the setup wizard or implicitly unlock a desktop keyring. Explicit logout with a provider can recover even if settings.json is malformed. An explicit connection check, `gocode config test --allow-api-call`, sends a small model request and can incur charges.

Other commands:

- `gocode config`: display effective non-secret settings.
- `gocode config set model MODEL`: save a model for the selected provider.
- `gocode login [openai|deepseek]`: enter a masked key and save it in the OS store.
- `gocode logout [openai|deepseek]`: remove the saved provider key; does not unset environment variables.
- Inside the TUI, `/provider` opens configuration, `/login` changes the active provider's key, `/config` shows active settings, and `/model NAME` changes the active model for this session. Changing providers creates a fresh session.

Reading files and searching the workspace needs no approval. GoCode asks before writing files or running shell commands: press `y` in the popup to allow one action, `n` or Esc to refuse. Type `/help` inside the session for every command and key.

### Step 3 — Update or uninstall

- **Update:** run `gocode update` for the newest stable release, or re-run the versioned install command to pin a version. Stable builds also show a notice when a newer release exists (a best-effort daily check; disable it with `GOCODE_NO_UPDATE_CHECK=1`). Updates never silently downgrade, and no background service runs.
- **Uninstall:** delete the program (`~/.local/bin/gocode` or `%LOCALAPPDATA%\GoCode\bin\gocode.exe`) and optionally its PATH entry. Your settings, saved sessions and OS credentials are left untouched. Run logout for each provider before uninstalling if you also want to remove stored credentials.

### If the install fails

| Symptom | Likely cause and fix |
| --- | --- |
| Download returns `404` / "not found" | Check that the release exists and the version in the URL is correct. |
| `checksum` / digest mismatch | The download was corrupted or incomplete. Nothing was replaced — run the command again. |
| `gocode: command not found` right after installing | This shell has an old PATH. Re-run the `export PATH=...` line or open a new terminal. |
| PowerShell says running scripts is disabled | Your execution policy blocks scripts. Use the manual archive method below; do not change the policy. |

A SHA-256 checksum proves the file arrived intact. It is **not** a signature and does not protect you if the publisher's own files were tampered with.

### Manual archive install (CI candidates or blocked scripts)

Download the archive for your system and its matching `.sha256` file from the [release page](https://github.com/ckyong826/gocode/releases/tag/v0.1.0), verify the hash, then extract and add the folder to your PATH.

```bash
# Linux
sha256sum -c gocode-v0.1.0-linux-amd64.tar.gz.sha256
tar -xzf gocode-v0.1.0-linux-amd64.tar.gz
export PATH="$PWD/gocode-v0.1.0-linux-amd64:$PATH"
```

```powershell
# Windows
Get-FileHash -Algorithm SHA256 .\gocode-v0.1.0-windows-amd64.zip
Expand-Archive .\gocode-v0.1.0-windows-amd64.zip -DestinationPath .
```

## Build from source

For source builds, use Go 1.26 or newer (CI and packaging use the version in `.go-version`).

```bash
git clone https://github.com/ckyong826/gocode.git
cd gocode
go build -o gocode ./cmd/gocode      # Windows: go build -o gocode.exe ./cmd/gocode
./gocode --version
```

Start it as in step 2, but run `./gocode` instead of `gocode`. Optionally check the build:

```bash
go test ./... && go vet ./...
```

The separate evaluation tool builds with `go build -o gocode-eval ./cmd/eval`.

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

Flags override environment provider/model defaults, which override settings and built-in defaults. Keys are resolved from an explicit setup/session key, then the selected provider environment variable, then the OS credential store for interactive use. No key field exists in settings.json. Secure storage is scoped by OS account, configuration directory and provider; it is not protection against malicious commands running as the same OS user. Full access must be requested explicitly as a flag. Global `AGENTS.md` in the GoCode config directory, the discovered Git repository-root `AGENTS.md`, and workspace-root `AGENTS.md` are read before every prompt in increasing precedence, without widening tool access. Nested per-file instructions are not discovered.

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
