# GoCode interaction design

## Reference findings and current gaps

| Interaction | Claude Code | Codex CLI | GoCode before this PR |
|---|---|---|---|
| Drafting | Multiline entry, history search and external editor | Composer recall and transient menus | Multiline rune buffer, Alt+arrow history, slash completion |
| Reading during execution | Terminal interaction and transcript controls | Fullscreen pins the composer and offers Ctrl+End | Wheel and page keys move through an anchored transcript. Returning to the tail takes repeated page presses. |
| Choosing context | @ references | File mentions in composer | Slash menu covers commands only |
| Decisions | Permission prompts | Focused approval surface near composer | Inline paged review, with approval keys taking priority |

Claude documents shell-dependent multiline shortcuts. Show the bindings that the installed client handles. [Interactive mode](https://code.claude.com/docs/en/interactive-mode)

Codex routes input to the focused surface before handling global commands. GoCode should retain approval and picker priority when adding transcript shortcuts. [Composer source](https://github.com/openai/codex/blob/main/codex-rs/tui/src/bottom_pane/mod.rs) · [CLI features](https://developers.openai.com/codex/cli/features/)

Users report losing their reading position while drafting and visible cursor movement under streaming load. Test typing while detached from the tail and scrolling under output. [Reading while drafting](https://github.com/openai/codex/issues/28828) · [Streaming jank](https://github.com/openai/codex/issues/11063)

## What changed on the review branch

| Before | Current behavior |
|---|---|
| Page repeatedly to reach the tail | Ctrl+End follows the latest output. Ctrl+F finds earlier transcript lines. |
| Recall prompts one at a time | Ctrl+R searches session prompts. Ctrl+G opens the draft in an external editor. |
| Type workspace paths manually | @ searches directory entries asynchronously and inserts a path. Native reads load contents when needed. |
| Review the full replacement text | The popup leads with a replacement hunk, line counts and an explicit decision. |
| Session list shows IDs and times | The first prompt supplies a readable preview when available in the bounded read. |

Developers described valuing inline diff review while finding fullscreen mouse capture and lost scrollback frustrating during long sessions. Others reported flicker in tmux or SSH. These are individual reports. GoCode retains the docked composer, offers a plain transcript on exit, and exposes Ctrl+L to repaint a damaged screen. [Selection and scrollback discussion](https://www.reddit.com/r/ClaudeCode/comments/1uqd3af/claude_code_cli_terminal_change/) · [Flicker report](https://www.reddit.com/r/ClaudeCode/comments/1qfpugq/fix_for_claude_code_terminal_flickering/) · [Claude Code redraw shortcut](https://code.claude.com/docs/en/interactive-mode)

OpenCode supports attaching a file range, editing prompts externally and separate steering and queue controls. GoCode inserts a path reference and uses its existing native read boundary to bound fetched content. Enter during execution leaves the next draft editable. [OpenCode TUI reference](https://opencode.ai/docs/cli/tui/)

## Layout studies

Each sketch uses one terminal cell per ASCII character. G marks the existing pixel mascot. Widths are target viewport widths.

### Docked composer, 40 columns

    G GoCode   model
      Read internal/client/tui.go
      Found the key handler.
    
    > explain this change
    Ctrl+End latest

One reading column preserves space for paths. Approvals can borrow transcript rows above the draft. Select this direction because the current renderer already supports it at multiple widths.

### Activity rail, 80 columns

    G GoCode
    Found the key handler.                    | Running  2s
                                              | read tui.go
    > explain this change

Persistent activity is easy to scan. The divider reduces width for diffs and requires a second narrow-terminal layout.

### Inline transcript, 60 columns

    G GoCode
    > explain this change
      Read internal/client/tui.go
      Found the key handler.
    >

Native selection and scrollback are attractive. Reflowing partially streamed Markdown and anchoring approvals depend on terminal behavior. This direction needs separate emulator verification.

## Delivery order

1. Navigation and paste responsiveness. High impact, local changes. Verify detached reading, jump to tail, wide characters and long paste.
2. Workspace mentions. High impact, moderate complexity. Search paths asynchronously through existing workspace boundaries. Complete a reference in the draft and fetch content through the existing read tool only when needed.
3. Tool review and approvals. High impact, higher risk. Drive previews from execution events and retain canonical authorization decisions. Session grants require an exact operation identity.
4. History search, editor handoff, session previews and display refinements. Check modal cancellation, draft restoration, terminal resizing and provider errors in a PTY.

## Linux terminal verification

Built the CLI from the Windows working tree at 7c0334b (including local mascot edits) with Go 1.25 for Linux. Ran it in Docker with a PTY, a fixture DeepSeek credential and networking disabled. The PTY host exposed all eight suggestions at once. Sending a slash, seven individual Down keys, Tab and Enter produced the following selected rows, excerpted from actual terminal output with ANSI styling removed.

    › /help  Show commands and shortcuts
    › /new  Start a new session
    › /resume ID  Browse sessions or resume by ID
    › /model [name]  Show or change model
    › /thinking [on|off]  Configure DeepSeek reasoning
    › /status  Show workspace, model and context
    › /details  Toggle expanded tool output
    › /exit  Exit GoCode

Tab changed the draft to /exit and restored the idle footer. Enter exited with status 0. This run verifies keyboard navigation and completion in a Linux process. Narrow-menu clipping and native Windows input still require separate checks.

## Native Windows terminal verification

Ran a fresh Windows amd64 executable in a PowerShell PTY with an isolated session directory. Typed draft and X separately. Ctrl+Z restored draft, Ctrl+Y restored draftX, Ctrl+C cleared it, and /exit exited with status 0.

The initial Windows frame began with Workspace. The renderer produced one extra row, causing Bubble Tea to discard the top row. After removing the trailing newline and rebuilding, the same terminal displayed the compact gopher, GoCode, model and context on its first row. A regression test checks the full row count including blank lines.

### Workspace mentions in a Windows PTY

Created 1,500 Go files alongside a directory named `team @work`. In the actual CLI, typing `Read @team` offered the directory. Tab opened it, `ab` matched `a@b.go`, and a second Tab inserted `Read @"team @work/a@b.go" `. Ctrl+Z restored the nested query and its suggestion. Ctrl+C cleared the draft and /exit returned status 0. This checks selection and editing against a populated directory. It does not measure lookup latency.

### Mention filtering on repeated frames

BenchmarkMentionRedraw filters a fixed draft against 1,501 paths, with the single match last. Three Linux amd64 runs on an Intel Core Ultra 7 165H took 225–235 µs per call before caching and 106–108 ns after caching, with allocations falling from three to zero. This measures the suggestion lookup during an unchanged redraw. Filesystem latency, first-query latency and full-frame rendering are outside the benchmark.

BenchmarkMentionQueryChange alternates two queries against the same paths to exercise typing and backspace. Checking display safety after fuzzy matching reduced lookup time from 226–231 µs to 44–47 µs in two Linux amd64 runs on the same processor. Every displayed match still passes the safety check. Both versions allocated 88 bytes per lookup.

BenchmarkMentionPathsLargeDirectory measures opening a directory and collecting 1,501 selectable paths through the workspace boundary. Two Linux Docker runs on the same processor took 13.2 and 14.3 ms per lookup, allocating about 4.62 MB each. Fixture creation was excluded. These are repeated local filesystem reads. Network mounts, cold storage and terminal rendering require separate measurements.

### Native write approval in a Linux PTY

The opt-in TestInteractiveWriteFixture runs the production Bubble Tea program, scripted provider and native file executor in an isolated temporary workspace. Run the compiled client test binary in a terminal with GOCODE_PTY_WRITE_FIXTURE=1 and -test.run=TestInteractiveWriteFixture. Type write, press Enter, select Allow once with Left, confirm with Enter and type /exit.

Observed the exact arguments for a.txt above the composer, the highlighted selection, the succeeded status, file written, and the assistant reply done. After exit, the fixture checked the file contents and provider sequence and returned status 0. The run used Linux amd64 with container networking disabled.

With GOCODE_PTY_WRITE_FIXTURE=deny, Right selected Deny. Enter produced write [denied] and result: permission denied. The fixture verified that a.txt still contained old and that the scripted provider received the denial. In the same PTY, Ctrl+R found the earlier write prompt and Esc restored the draft. Ctrl+F found the denial in the transcript; Enter jumped to it and preserved the draft. /exit returned status 0.

### External editor in a Linux PTY

In an offline 80×24 Linux PTY, the CLI displayed the draft original. Ctrl+G invoked an external sed process configured through VISUAL. GoCode regained the terminal and displayed edited. Ctrl+Z restored original, Ctrl+C cleared the composer, and /exit returned status 0. The monochrome compact gopher and byte-budget header remained visible after the handoff. This verifies process handoff and draft recovery with a deterministic editing command. A Windows-hosted Docker terminal also displayed edited, but its control-key sequence ended with status 1; native Windows editor recovery remains unverified.

### Native workspace exploration

In two 80×24 Linux PTY sessions, the production TUI ran the native read and search tools in default permission mode with a scripted provider. The only input before completion was the prompt and Enter. Read showed a.txt and result: old. Search showed the literal query, directory and result: a.txt:1: old. Both displayed succeeded and run.completed, verified the expected result sent back to the provider, and exited with status 0. Reproduce using GOCODE_PTY_WRITE_FIXTURE=read or search and enter the corresponding prompt.

### Shell decisions, draft input and resize

Two offline Linux PTYs exercised a compound shell command under default permissions. Both displayed approval before execution. After approval, stdout showed started while the command was still running. Resizing from 100×32 to 62×22 and typing next draft during a two-second delay preserved input through completion. The transcript showed exit 7 and stderr: diagnostic. The denial session returned permission denied to the scripted provider. Both fixtures exited successfully. Reproduce with the shell and shell-deny fixture modes and prompt shell.

### Cancel after large shell output

The Linux PTY shell-cancel fixture requests a command that prints 20,000 numbered lines, sleeps for ten seconds, then writes a file. After approval, the compact transcript displayed stdout. The composer accepted a next-turn draft while the command was active. Escape returned the interface to idle in 16 ms in this run, displaying run.cancelled and an interrupted tool status. Ctrl+C cleared the draft and /exit succeeded. The fixture checked that the original file contents remained intact at exit and the scripted provider received exactly one request. This single timing includes terminal rendering in the local Linux container.

### Offline provider and post-exit transcript

The Linux CLI ran with container networking disabled, a fixture API key and an unreachable proxy. Submitting offline prompt ended with run.failed and open model stream: model HTTP request failed. The idle composer immediately accepted a second draft. After clearing it and exiting with --print-transcript, the PTY emitted the submitted prompt and provider error after the alternate-screen exit sequence. The unsent draft was absent from this plain transcript. No provider charges were incurred. The observed generic failure hint was subsequently revised to expose Alt+Up prompt recall for manual retry.

### Clean Windows branch verification

At commit b248caa, exported the Git tree into a temporary directory, compiled all 14 package test binaries for windows/amd64, and executed them natively from their package directories. All passed. The evaluation package also invokes go as a subprocess and passed after supplying the matching portable Go 1.25.14 Windows toolchain. This run excluded the local mascot edits and untracked binary. Interactive fixtures are opt-in and verified separately.

### Replay the approval

Run `asciinema play docs/approval-demo.cast` to watch the actual 90×28 Linux terminal session. The capture uses the clean b248caa source snapshot and the native write fixture. It shows the approval request, keyboard selection, completed write and return to the composer. [Download recording](approval-demo.cast)

### Restore a previous session

Two separate CLI processes shared an isolated session directory in a 48×19 Linux PTY. The first submitted review parser behavior against an offline provider, then exited. The second opened /resume and showed two dated entries, with the active session marked current and the earlier session labeled by its prompt. Down and Enter restored the first process's exact session ID. Both processes exited successfully.

### Native Windows editor recovery and session rename

Built the Windows CLI from the clean af7485d Git tree. In a native PowerShell PTY, Ctrl+G handed the draft to a deterministic external PowerShell editing helper. The composer displayed edited-on-windows on return and Ctrl+Z restored original. After clearing the draft, /rename first title followed by /rename second title produced two confirmations. The /resume picker displayed second title. Esc returned to the composer and /exit returned status 0. The native client regression for repeated rename and a Unicode title also passed.

In a 42×10 Linux PTY, the initial slash menu clipped the last command. Successive Down keys selected all nine registered commands, including /rename. Tab completed /exit, and Enter exited successfully. The clipped-menu footer now includes the selected position and total; a regression covers wrapping from the first to the last item.

### Large bracketed paste

A 72×22 Linux PTY delivered 32,511 bytes between the terminal bracketed-paste markers. The payload contained 2,500 CRLF-terminated lines followed by a Chinese greeting. The composer displayed the final line, and one Ctrl+Z restored the pre-paste draft. A second 65,536-byte paste into that nonempty draft produced the 64 KiB limit notice. The process exited successfully. This exercises the terminal input protocol independently of OS clipboard integration.

### Mention completion during shell execution

In an 86×26 offline Linux PTY, the activity row showed elapsed time, shell, stdout and the compound command while the compact transcript showed recent output. During the running command, typing check @a offered a.txt. Enter left the draft pending, Tab inserted the path, and Escape cancelled the run. Typing another character after cancellation confirmed the complete draft was still editable. The fixture passed on exit. The running footer now says to send after completion.

### Native Windows shell cancellation

In a Windows PowerShell PTY the shell-cancel fixture requested 20,000 output lines followed by a 45-second delay and a file write. After approval, the terminal showed compact stdout and accepted the draft retained. Escape produced run.cancelled. Typing ! displayed retained!, confirming the draft remained editable. The fixture verified the original file contents at exit and returned status 0.

### Session approval commands in a Linux PTY

Built the CLI from the working tree at 93a608a, including local mascot edits, and ran it in an offline Docker PTY with a temporary configuration directory. In a fresh session, entering `/permissions` displayed “Exact-action session approvals: 0. Use /permissions clear to revoke all.” Entering `/permissions clear` displayed “All session approvals revoked.” The CLI accepted `/exit` and exited with status 0. This run exercised an empty grant set. The client regression test covers clearing a populated set.
### Large draft frame generation

BenchmarkConversationFrameLargeDraft renders a 90×28 frame with 500 transcript entries and a 60 KB ASCII draft after warming the transcript cache. On Linux amd64, two runs measured 3.67–4.18 ms per frame before the composer wrote runes directly and 1.67–1.76 ms afterward. Allocations fell from 64,260 to 4,259 per frame. This measures GoCode's View call and excludes terminal I/O and emulator painting.

## Action-oriented tool rows

The transcript now presents native tool calls using human-readable action labels
(Read, List, Search, Edit, Write and Run) rather than raw tool identifiers.
Each call retains one entry from request through approval, execution and completion.

```text
● Read internal/client/tui.go
  └ Read 120 lines · Ctrl+O details
● Search "handler" in internal
  └ Found 4 matching lines · Ctrl+O details
● Edit internal/client/tui.go
  └ File edited
● Run go test ./...
  └ succeeded · exit 0
    stdout: ok internal/client
```

Successful native read/list/search results are summarized by returned lines or
entries, with explicit search/list truncation when the native result reports it.
Ctrl+O reveals retained arguments and complete retained output; errors, denials,
cancellation, shell diagnostics and exit codes remain visible in compact mode.
The tool executor, approval payload, provider message history and session format
do not change. The summary is display-only, not a replacement for the tool result.

The same labels drive live activity. Tests exercise compact and detailed
rendering, narrow widths, unknown tools, failure/denial/cancellation and live
output reconciliation. Real-terminal visual acceptance is separate from these
rendering tests.

## Focused approval decisions

The approval surface stays docked above the existing draft. It presents an
action-specific heading, paginated command or replacement preview, and two
stable decision rows. Number keys select Allow once (1), Deny (2), denial
feedback (3), or repeat exact arguments for an eligible native action (4).
Enter confirms the selected allow/deny/repeat action; feedback Enter submits a
denial. Existing y/n, left/right, f/s shortcuts remain compatible. Escape still
cancels the active run. Shell commands never qualify for session grants.

The raw original argument review remains available in the paginated body.
Allow decisions require the last review page, and pressing Enter without a
choice never approves. The compact narrow-terminal version retains the decision
keys and page navigation. Feedback keeps its cursor visible as the terminal
narrows. This is a presentation and input-routing change, not a change to the
executor's permission policy or the existing session-grant identity semantics.

### Bordered approval panel

Approval review uses a real cell-aligned rounded terminal frame, with a title,
padded command or diff review, an internal divider, and numbered choices.
The original JSON remains reviewable but no longer repeats the raw tool name
on a separate line. Its styling is secondary to the action preview.
The frame and pagination share the same width/height budget. Small terminal
heights fall back to the unframed controls so the draft, review and decisions
remain reachable. Tests check rendered border alignment, CJK text, pagination,
choice focus, exact payload and viewport bounds. No permission-policy changes.

### High-priority safety correction

Whole-file writes are no longer eligible for reusable session grants. Identical
write arguments can overwrite a file that the user has changed since the first
approval, because the native write has no expected-old-content precondition.
Only native edit grants remain eligible, and their exact old/new text and path
are matched by the existing grant identity. Native edit execution still verifies
a unique old-text occurrence and rechecks the file contents before replacement.
This does not promise transactional isolation or undo. Default-mode writes and
shell commands always require fresh approval; read-only and explicit full-access
mode policies are unchanged. Regression coverage checks even a stale matching
write grant cannot bypass review, the repeat shortcut cannot approve a write,
and denial is delivered to the executor.
