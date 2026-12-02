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

No macOS or arm64 claim. No auto-updater, installer framework, new agent capability, or published release in this increment.
