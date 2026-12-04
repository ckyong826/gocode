# Phase 1F — First-run onboarding

Scope authority: #23. This increment changes client configuration, not the agent protocol or permission model.

## Current ownership and first change

The existing client config.go loads settings, parses flags, selects provider/model and resolves the API key. The provider/openai adapter owns supported dialects, credential environment names and credential syntax; cmd/eval uses that adapter's environment-only lookup. The client alone owns interactive credential precedence. F001–F003 specify explicit session > selected provider environment > trusted provider-scoped lookup, unsupported providers, sanitized store failures and startup composition. The new resolver delegates identity and validation to the existing adapter rather than duplicating its provider table. Normal interactive startup now uses native credential storage; headless startup remains environment-only.

## Implementation contracts

- Keep non-secret settings in the existing settings.json, with flag > environment > saved settings > defaults. Reuse the existing loader; validate a complete replacement before atomic persistence. Reject unknown/duplicate fields and credentials. Preserve unrelated settings, do not persist full-access mode, and ensure a failed write leaves the old settings intact. Serialize writes with an exclusive settings.lock file. A crashed process can leave a stale lock; remove only after confirming no GoCode configuration command is running.
- Add provider-scoped secure storage in the client layer, not in the provider adapter or agent core. Windows Credential Manager uses generic credentials through the native API. Linux uses Secret Service via secret-tool (optional runtime dependency, bounded subprocess I/O and timeout, key on stdin only). Scope stored keys by OS user, absolute configuration directory and provider. No plaintext fallback. Explicit session-only or environment-only mode when OS storage is unavailable. A nonempty invalid higher-priority key is an error, not a reason to silently use a lower-priority credential.
- Explicit login/logout affect only the selected provider's saved credential. Report environment overrides without exposing values; removing a saved key does not clear a caller's environment. Never accept a key on argv or store it in session/trace/settings. Mask interactive input. Never pass key contents as a subprocess argument or through an inherited environment. Store diagnostics must be redacted.
- CLI and TUI share one configuration service. First-run setup only for interactive TTYs; --help, --version, update and one-shot/CI must never prompt or trigger a model request. Paid connection tests require explicit user opt-in. Cancellation before commit leaves settings and key unchanged. Once a confirmed write starts it finishes; setup saves the OS key first and restores it on settings-write failure where possible. Two independent stores cannot be crash-atomic. If recovery fails use login/logout.
- /provider and /login require idle state. Changing provider may invalidate history; require a new session instead of silently reusing incompatible history. /model uses existing registry and runtime validation; do not invent a remote catalog. Preserve permission authority and never replay previous tools.

## Threat model

OS credential storage protects against accidental plaintext exposure, not a malicious process running as the same OS user. GoCode's ordinary approved shell is unsandboxed; same-user commands may access credential stores or other process resources. Do not claim secret isolation. Existing environment filtering remains in force. No automatic model calls, new provider, release publication or license decision in this PR. Explicit config test --allow-api-call is the only setup-related model request.

## Verification

F001–F010 cover credential precedence, safe settings persistence, secure-store failure, session-only use, strict settings, masked wizard/cancellation, new-session provider switching and headless command dispatch. F011 is an explicitly opted-in native store round trip using synthetic keys: GOCODE_TEST_OS_CREDENTIALS=1 go test ./internal/client -run '^TestF011_' -count=1 -v. A passing fake store test is not proof of native OS behavior. Full CI, native-store round trip and actual terminal acceptance must be verified separately; existing environment-only eval behavior remains unchanged.

## Review remediation

- Resolve the final provider before selecting its saved model; explicit model flags and environment model overrides still win.
- Implicit native credential lookup requires interactive execution, terminal capability and non-CI mode. One-shot requests attached to a terminal stay environment-only. Explicit setup/login reject CI.
- Explicit provider logout needs only the configuration home and provider identity; it shares the writer lock without parsing unrelated settings. Provider login also uses that lock without re-reading preferences.
- Propagate caller context through credential lookups and native operations. Confirmed writes use a cancellation-independent context to finish commit/rollback; Linux subprocesses remain time-bounded. Windows synchronous native calls cannot be interrupted after entering the OS.
- Discard a newly created session on failed or cancelled provider switch before releasing its session lock. No previous history is deleted.
- F012–F019 cover lookup eligibility, final-provider model precedence, rollback, failed switch cleanup, recovery logout, cancellation, fake HTTP connection probing and simulated restart. Native keyring round trips and actual terminal acceptance remain separate release gates.
