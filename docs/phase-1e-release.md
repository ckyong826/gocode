# Phase 1E — Packaging and release readiness

Scope authority: issue #6. Phase 1D implementation merged at a1c0824; #5 remains open for the real model baseline.

## 1E.1 — Native packages

CI builds only after the normal Windows/Linux and isolated evaluator jobs pass. A common PowerShell 7 script builds a native amd64 binary from the exact clean checkout, embeds the requested version, and uses Go's VCS build metadata. No new runtime dependency. Artifacts use v0.1.0-dev, not an approved release tag.

The script creates a ZIP on Windows or tar.gz on Linux, writes a SHA-256 checksum, extracts to a path with spaces, and verifies the extracted executable's exact version, commit, and help without provider credentials. GitHub Actions retains candidates for 14 days. These are CI artifacts, not published releases. Checksums detect corruption; they are not signatures. -trimpath and pinned dependencies make the build procedure repeatable, not a proof of bit-identical builds across toolchains.

To reproduce on the corresponding native amd64 platform (PowerShell 7 and Go installed), from a clean checkout:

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

Stable builds check the public GitHub latest-release endpoint asynchronously in the TUI, with a five-second HTTP timeout and a best-effort 24-hour cache in the configuration directory (including failed checks). Source and prerelease builds skip checks; set GOCODE_NO_UPDATE_CHECK=1 to opt out. No telemetry, model credentials or automatic binary replacement. One-shot prompts do not check. Concurrent processes may race on the cache. The explicit gocode update command bypasses the cache and selects only a numerically newer stable release. It reuses the embedded canonical platform installer and defaults to the native per-user installation path. No provider configuration is required. Windows attempts replacement or rename/restore on a locked image; if the OS refuses it, close GoCode and use the manual installer. A retained previous image may be deleted after GoCode exits. No background update service. Hosted release downloads, Windows running-image replacement and final release acceptance require actual verification; checksum is not a signature. Custom installs and development builds upgrade manually.

A hard interruption during the Windows rename fallback can leave the original executable at the reported .gocode-previous-*.exe path; restore it manually if needed. The ordinary installer remains the recovery method. The current CI tests must establish running-image replacement before claiming Windows self-update works.
