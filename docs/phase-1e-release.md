# Phase 1E — Packaging and release readiness

Scope authority: issue #6. Phase 1D implementation merged at a1c0824; #5 remains open for the real model baseline.

## 1E.1 — Native packages

CI builds only after the normal Windows/Linux and isolated evaluator jobs pass. A common PowerShell 7 script builds a native amd64 binary from the exact clean checkout, embeds the requested version, and uses Go's VCS build metadata. No new runtime dependency. Artifacts use v0.1.0-dev, not an approved release tag.

The script creates a ZIP on Windows or tar.gz on Linux, writes a SHA-256 checksum, extracts to a path with spaces, and verifies the extracted executable's exact version, commit, and help without provider credentials. GitHub Actions retains candidates for 14 days. These are CI artifacts, not published releases. Checksums detect corruption; they are not signatures. -trimpath and pinned dependencies make the build procedure repeatable, not a proof of bit-identical builds across toolchains.

To reproduce on the corresponding native amd64 platform (PowerShell 7 and the exact Go compiler specified in `.go-version` installed), from a clean checkout:

```powershell
$rev = git rev-parse HEAD
./scripts/package.ps1 -Version v0.1.0-dev -OutputDirectory (Join-Path ([IO.Path]::GetTempPath()) "gocode-dist-$rev") -ExpectedRevision $rev
```

The destination must not exist. Source builds report dev; --version requires no API key, workspace or configuration.

## Remaining release gates

- Audit all Phase 1 requirements and safety boundaries; run dependency vulnerability review.
- Verify actual terminal workflow on both platforms in disposable repositories, including approval, test execution, denial, failure, cancellation and resume.
- Complete live model baseline and agree on a measured release threshold; no unapproved spending.
- Finish installation/troubleshooting and release notes, then maintainer approves tag and publication.

No macOS or arm64 claim, new agent capability or published release in this increment.

## Native command-line installation

Use the same versioned release assets as packaging, not a second distribution pipeline. Linux Bash and Windows PowerShell installers are pinned to the requested release version. They download the archive and checksum, validate the expected filename/digest, extract only the executable to a temporary file in the destination, verify its version and replace the installed executable. Linux leaves shell startup files untouched; Windows adds the user PATH entry unless NoPath is set. No elevation, package registry, auto-update service or Go/Node runtime. Local asset overrides exist for credential-free CI tests of the real installer; CI verifies initial install, rejection of a corrupt checksum without replacing the executable, and reinstall. The hosted download path and Windows user PATH mutation are not exercised in CI. GitHub release tag and assets must be published together after maintainer approval; no release exists yet. Checksums are integrity checks, not cryptographic signatures.

Distribution also requires a maintainer-approved project license and any applicable third-party attribution/notice files. The repository currently has no declared license; do not assume public visibility grants redistribution rights.

## 1E update notification and explicit update

Stable builds check the public GitHub latest-release endpoint asynchronously in the TUI, with a five-second HTTP timeout and a best-effort 24-hour cache in the configuration directory (including failed checks). Source and prerelease builds skip checks; set GOCODE_NO_UPDATE_CHECK=1 to opt out. No telemetry, model credentials or automatic binary replacement. One-shot prompts do not check. Concurrent processes may race on the cache. The explicit gocode update command bypasses the cache and selects only a numerically newer stable release. It reuses the embedded canonical platform installer and defaults to the native per-user installation path. No provider configuration is required. Windows attempts replacement or rename/restore on a locked image; if the OS refuses it, close GoCode and use the manual installer. A retained previous image may be deleted after GoCode exits. Both platform installers take an exclusive per-directory OS-backed lock at replacement. Concurrent installation fails with retry guidance. The explicit updater requests stable-only monotonic replacement, rechecking the installed executable version under the lock. Manual pinned installation still permits deliberate downgrades. Linux requires flock from util-linux; the lock file stays on disk but the OS releases the handle on exit. CI includes stable-version local asset fixtures, Windows PowerShell 5.1 invocation, stale and equal version checks, lock contention, and an injected local release lookup exercising the embedded installer. These tests do not exercise a publicly hosted release or a real terminal interruption. No background update service. Hosted release downloads, Windows running-image replacement and final release acceptance require actual verification; checksum is not a signature. Custom installs and development builds upgrade manually.

For the explicit Windows `gocode update` command, cancellation is honored before the installer starts. After launch the installer runs in a separate console process group and completes its transaction despite ordinary Ctrl+C or parent context cancellation; downloads retain their existing timeouts. This intentionally sacrifices immediate cancellation for installation integrity. Force-killing the installer, closing the console or losing power is still a hard interruption. A hard interruption during the Windows rename fallback can leave the original executable at the reported .gocode-previous-*.exe path; restore it manually if needed. The ordinary installer remains the recovery method. The current CI tests must establish running-image replacement before claiming Windows self-update works.

## Pre-release terminal UX

References: [Claude Code interactive controls](https://code.claude.com/docs/en/interactive-mode), [Codex slash-command source](https://github.com/openai/codex/blob/main/codex-rs/tui/src/slash_command.rs), [Codex transcript/composer architecture](https://github.com/openai/codex/blob/main/codex-rs/tui/src/chatwidget.rs). Adopt interaction patterns, not their code or unsupported capabilities.

- One typed command registry drives suggestions, dispatch and help; all implemented slash commands are discoverable, with prefix filtering and thinking-argument suggestions. Partial selection completes without executing. /resume opens a workspace-scoped picker via the same validated session-header scanner as --continue; direct IDs still use normal resume and locking.
- The composer uses a shared rune/cell layout for wrapped rendering and navigation. History restores the unsent draft. Editing is allowed during a model run; submission is blocked until idle. No parallel turns or queued prompts. Cancellation, exact-argument approval, permission modes and agent/session contracts remain unchanged.
- Each existing per-call transcript entry exposes the command/path, approval state, bounded output and final status; compact previews avoid flooding, and Ctrl+O or /details expands. The final structured result reconciles streams rather than adding a duplicate. Scroll anchoring compensates for added transcript rows; bounded transcript eviction can still remove old rows. Approval pages continue to require review of the last page before permitting a call.
- E201–E208 cover suggestions, multiline navigation/draft recall, per-call output, narrow layouts, workspace resume picker, approval arguments, draft during a run and scroll anchoring. Rendered view examples are logged in CI. These are deterministic model-view tests, not an actual interactive terminal visual audit. Manual smoke on Windows/Linux is still a release gate.

Deferred: native scrollback/copy mode, external editor, file mention picker, fuzzy search, mouse selection, true grapheme-cluster editing, model catalog discovery, advanced diff viewer, queued prompts, rich themes and agent features not in Phase 1. Existing alternate-screen rendering and bounded local transcript remain deliberate choices.

### better-tui integration

Merged the independent better-tui branch (99bb6af) into the release candidate, retaining Phase 1E packaging, updater, command picker, session picker, tool targets and active-run draft behavior. Added its pixel gopher, animation ticks, mouse wheel, stable top-row scroll anchor and Markdown layout improvements. Up/Down prioritize slash menus/session picker, then wrapped input movement, then transcript scrolling; Alt+Up/Down recall history. Approval navigation still requires the last page before allow. Startup release check and idle blink are scheduled together. Assistant text deltas are batched until the display tick or a semantic event boundary. Tests from both branches are retained and reconciled for the integrated key bindings. Real terminal review remains pending.

### Inline approvals and frictionless exploration

The animated mascot occupies the top-left header, not the input area. Approval requests appear as a paginated panel directly above the existing composer. Conversation remains visible, input is not editable while approval is pending, and only y on the last page permits the exact request; n denies, Esc cancels. Up/Down, PgUp/PgDn and mouse-wheel page the panel. No new broad approval bypass.

Native `read`, `list` and `search` use trusted CapabilityRead and require no approval in any mode. `list` reads one workspace directory; `search` scans case-sensitive literal text, with bounded directory entries, depth, files, bytes and results, skipping hidden entries, node_modules and links. Both reuse workspace checks, do not invoke shell processes and preserve existing filesystem race caveats. Arbitrary shell commands, including apparently read-only commands, continue to require approval in default mode because shell syntax, expansion and executable behavior may have side effects. Write/edit remain gated. The tool schema changed, so comparisons against earlier live benchmarks must record the harness revision.
