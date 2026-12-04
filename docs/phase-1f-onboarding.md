# Phase 1F — First-run onboarding

Scope authority: #23. This increment changes client configuration, not the agent protocol or permission model.

## Current ownership and first change

The existing client config.go loads settings, parses flags, selects provider/model and resolves the API key. The provider/openai adapter owns supported dialects, credential environment names and credential syntax; cmd/eval uses that adapter's environment-only lookup. The client alone owns interactive credential precedence. F001–F003 specify explicit session > selected provider environment > trusted provider-scoped lookup, unsupported providers, sanitized store failures and startup composition. The new resolver delegates identity and validation to the existing adapter rather than duplicating its provider table. Normal startup still supplies no store until the next increment; no actual keyring is implemented.

## Proposed implementation contracts

- Keep non-secret settings in the existing settings.json, with flag > environment > saved settings > defaults. Reuse the existing loader; validate a complete replacement before atomic persistence. Reject unknown/duplicate fields and credentials. Preserve unrelated settings, do not persist full-access mode, and ensure a failed write leaves the old settings intact. Define concurrent writer behavior before implementation.
- Add provider-scoped secure storage in the client layer, not in the provider adapter or agent core. Windows Credential Manager and Linux Secret Service are candidates; select concrete implementations after reviewing OS APIs, dependencies and headless behavior. No plaintext fallback. Explicit session-only or environment-only mode when OS storage is unavailable. A nonempty invalid higher-priority key is an error, not a reason to silently use a lower-priority credential.
- Explicit login/logout affect only the selected provider's saved credential. Report environment overrides without exposing values; removing a saved key does not clear a caller's environment. Never accept a key on argv or store it in session/trace/settings. Mask interactive input. Never pass key contents as a subprocess argument or through an inherited environment. Store diagnostics must be redacted.
- CLI and TUI share one configuration service. First-run setup only for interactive TTYs; --help, --version, update and one-shot/CI must never prompt or trigger a model request. Paid connection tests require explicit user opt-in. Cancel without committing unintended settings/credentials; define rollback/recovery for the two separate stores.
- /provider and /login require idle state. Changing provider may invalidate history; require a new session instead of silently reusing incompatible history. /model uses existing registry and runtime validation; do not invent a remote catalog. Preserve permission authority and never replay previous tools.

## Threat model

OS credential storage protects against accidental plaintext exposure, not a malicious process running as the same OS user. GoCode's ordinary approved shell is unsandboxed; same-user commands may access credential stores or other process resources. Do not claim secret isolation. Existing environment filtering remains in force. No automatic model calls, new provider, release publication or license decision in this PR.

## Verification

F001–F003 are the first deterministic contract tests. Later increments must test secure-store failure/cancellation, restart, provider separation, override behavior, atomic settings writes, noninteractive dispatch, TUI switching, and secret leakage using synthetic keys and fake stores/HTTP. Exercise actual OS storage only in explicitly supported test environments. Update architecture and release docs when implementation lands; existing environment-only eval behavior remains unchanged.
