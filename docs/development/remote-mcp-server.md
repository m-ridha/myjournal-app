# Remote Stateless MCP Server (`https://myjournal.ink/mcp`)

*   **Author:** m-ridha
*   **Status:** Implemented (authoritative living contracts reside in `requirements.md`, `architecture.md`, and `operations.md`)
*   **Date:** 2026-12-02

--------------------------------------------------------------------------------

## Overview

Expose `myjournal-app`'s five core journal operations (`list_entries`, `get_calendar`, `get_entry`, `save_entry`, and `delete_entry`) as a remote, stateless Streamable HTTP Model Context Protocol (MCP) server at `https://myjournal.ink/mcp`. Any `myjournal.ink` user can connect external AI agents—including Claude, Codex, Gemini, Antigravity, and OpenCode—to read and update their own Google Drive journal entries using their existing Google Sign-In (`openid`, `email`, `profile`, and `drive.file` scopes unchanged).

## The Problem

People who keep their daily entries in `myjournal.ink` cannot let their own AI agents inspect past notes, check calendar history, write drafts, or clean up entries without manually copying text into chat or connecting generic Google Drive integrations with broad account access. At the same time, `myjournal-app` has no database or server-side session store, runs on a single Railway replica, and relies on `HttpOnly` browser cookies (`mj_session`) that remote MCP clients do not share.

Adding a database-free OAuth 2.1 wrapper and stateless MCP endpoint lets any user authorize their AI agent directly through `myjournal.ink`'s existing Google Sign-In flow while keeping all journal data in the user's Google Drive and protecting the single replica against rapid agent request bursts.

## Goals

*   **Remote MCP Endpoint:** Serve stateless Streamable HTTP (`POST /mcp`) using `github.com/modelcontextprotocol/go-sdk`, while returning `405 Method Not Allowed` on `GET /mcp` (no long-lived SSE streams).
*   **Full Journal Tool Parity:** Expose all five core journal operations as MCP tools (`list_entries`, `get_calendar`, `get_entry`, `save_entry`, `delete_entry`), keeping Settings, Sign-Out, and Disconnect web-only.
*   **Safe LLM Ergonomics & Date Fidelity:** Match web app date rules with an optional IANA `timezone` parameter (defaulting to UTC), allow `save_entry` without requiring `base_version` (supporting optional optimistic concurrency when provided), mark both `save_entry` and `delete_entry` with `destructiveHint: true` as a host hint, and return compact `dates_with_entries` output from `get_calendar`.
*   **OAuth-2.1-Only Stateless Auth:** Authenticate MCP clients exclusively via RFC 9728 / RFC 8414 discovery, stateless Dynamic Client Registration (`redirect_uri` restricted to `https://` or exact loopback), PKCE, an explicit consent page naming the client and redirect host, short-lived encrypted auth codes with bounded replay protection, and 1-hour AES-GCM encrypted access tokens paired with 30-day refresh tokens capped at the original `Session.IssuedAt + 30d`.
*   **Replica Protection:** Enforce bounded per-user token bucket rate limiting on `/mcp` using `golang.org/x/time/rate` and bounded pre-auth IP rate limiting on `/oauth/*` so one client loop cannot exhaust Google OAuth quotas or process memory.
*   **User Disclosure:** Update `/help`, `/privacy`, and `/terms` (in EN and ID) to explain user-authorized MCP access and state that Web Disconnect revokes all sessions together while Web Logout does not revoke MCP tokens.

## Non-Goals

*   Introducing a production database, Redis, or server-side session/token store.
*   Supporting manual API keys or copy-paste Bearer tokens in `/settings`.
*   Exposing account Settings, Sign-Out, or Disconnect actions as MCP tools or resources.
*   Supporting long-lived server-initiated SSE streams over `GET /mcp`.
*   Supporting per-client individual token revocation without disconnecting the Google grant.
*   Running AI features or summarization inside `myjournal-app` itself, or broadening Google OAuth scopes beyond `drive.file`.
*   Supporting Client ID Metadata Documents (CIMD) outbound URL fetching in v1.

## Open Questions

None — all open architectural questions from the initial draft are resolved and incorporated below (`PROXY_IP_SOURCE` configuration for pre-auth rate limiting, and `PROVIDERS=local` requiring MCP OAuth 2.1 backed by the local dev account).

## Critical User Journeys (CUJs)

### CUJ 1: Connect an AI Agent via OAuth 2.1

*   **Given**: A user adds `https://myjournal.ink/mcp` (or `http://localhost:3030/mcp` under `PROVIDERS=local`) to Claude, Codex, Gemini, Antigravity, or OpenCode.
*   **When**: The client discovers `/.well-known/oauth-protected-resource` and `/.well-known/oauth-authorization-server`, registers via `/oauth/register`, opens `/oauth/authorize` with PKCE, and the user signs in with the configured provider (`google` or `local` dev account) and approves the consent screen showing the client name and redirect host.
*   **Then**: `myjournal` redirects back with a short-lived encrypted auth code, the client exchanges it at `/oauth/token` with PKCE `code_verifier`, and receives a 1-hour access token plus a 30-day refresh token capped at the original `Session.IssuedAt + 30d`.

### CUJ 2: Read, List, and Check Calendar History from an Agent

*   **Given**: An authenticated MCP client holds a valid Bearer access token.
*   **When**: The client invokes `list_entries`, `get_calendar` (optionally with `timezone`), or `get_entry` (optionally with `fresh: true` or `timezone`).
*   **Then**: The server verifies the Bearer token's AAD purpose and lifetime, applies the per-user token bucket limiter, authorizes through the provider store, and returns newest-first previews, compact `dates_with_entries` calendar data, or plain UTF-8/LF entry text and its current `version`.

### CUJ 3: Create, Update, and Trash Entries from an Agent

*   **Given**: An authenticated MCP client wants to write or delete a past or present entry (respecting the resolved `timezone`).
*   **When**: The client calls `save_entry` (with `date`, `text`, and optional `base_version` and `timezone`) or `delete_entry` (both marked `destructiveHint: true` as a host hint).
*   **Then**: When `base_version` is omitted on `save_entry`, the server reads fresh first and chains the observed version so existing entries save without a caller-supplied version; when `base_version` is supplied, conflicts fail explicitly; `delete_entry` moves the Drive file (or local entry) to Trash.

### CUJ 4: Revoke Access Across All Connected Clients

*   **Given**: A user has connected both a browser session and one or more AI agents via MCP.
*   **When**: The user clicks Sign Out in the web header vs. Disconnect in Web Settings (or revokes `myjournal` in Google Account permissions).
*   **Then**: Web Sign Out clears only the browser cookie while MCP tokens remain usable until expiry or disconnect; Web Disconnect revokes the underlying Google grant and updates the process-local revocation cutoff, causing subsequent `/mcp` tool calls and `/oauth/token` refresh attempts to reject with unauthorized errors.

--------------------------------------------------------------------------------

## Technical Plan (Architecture)

### 1. Hexagonal Boundaries and Package Layout

All domain logic stays inside `internal/core/journal` and `internal/core/connection` without importing HTTP, OAuth libraries, or the MCP SDK. A new driving package `internal/driver/mcp/` sits beside `internal/driver/web/`, consuming `handler.JournalService` / `ServiceFactory`, `connection.Catalog`, `journal.Clock`, and a consumer-owned MCP token/transaction codec interface wired in `cmd/app/wire.go`.

```text
+-----------------------------------------------------------------------------+
| cmd/app (Wire composition root)                                             |
|  - Singletons: Registry, Cache, Clock, Codec, ReplayStore, RateLimiters     |
|  - RequestAuthority wrapper (when local provider enabled)                   |
+--------------------------------------+--------------------------------------+
                                       |
               +-----------------------+-----------------------+
               | Top-level HTTP mux (outside locale dispatch)  |
               v                                               v
+------------------------------+             +--------------------------------+
| internal/driver/mcp/         |             | internal/driver/web/           |
| - /.well-known/oauth-*       |             | - CrossOriginProtection (CSRF) |
| - POST /oauth/register       |             | - Locale dispatch (en / id)    |
| - POST /oauth/token          |             | - GET/POST /oauth/authorize    |
| - POST /mcp (go-sdk)         |             | - /api/v1/auth/* (cookie flow) |
| - Origin check & IP/user     |             | - Public docs (/help,          |
|   rate limits (x/time/rate)  |             |   /privacy, /terms)            |
+--------------+---------------+             +---------------+----------------+
               |                                             |
               +----------------------+----------------------+
                                      |
                                      v
+-----------------------------------------------------------------------------+
| internal/driven/session (AES-GCM + versioned AAD purpose tags)              |
| internal/core/{journal, connection} (pure domain services & rules)          |
| internal/driven/{provider/{google,local}, cache/cachestore, clock}          |
+-----------------------------------------------------------------------------+
```

To keep `web` free of MCP dependencies while adding `github.com/modelcontextprotocol/go-sdk/mcp` and `golang.org/x/time/rate`:

*   Update `.golangci.yml` by adding a `driving-mcp` Depguard rule scoped to `**/internal/driver/mcp/**.go` with `list-mode: strict`, allowing `$gostd`, `cloud.google.com/go/civil`, `github.com/go-chi/chi/v5`, `github.com/modelcontextprotocol/go-sdk/...`, `golang.org/x/time/rate`, `myjournal-app/internal/core`, and `myjournal-app/internal/driver/mcp` (plus `myjournal-app/internal/driver/web/middleware`).
*   Keep `driving-side` unchanged for `internal/driver/web/**` so `web` cannot import the MCP SDK or rate limiter package directly, and verify `scripts/shell/check-architecture.sh` probes remain intact.

### 2. Startup Configuration (`PROXY_IP_SOURCE`) and Local Provider

Add an explicit startup-validated `ProxyIPSource` field (`PROXY_IP_SOURCE` environment variable) to `internal/config/config.go`:

*   **Allowed values**: `""` / `"none"` (default; uses `r.RemoteAddr` host only), `"rightmost-xff"` (uses the rightmost valid IP in `X-Forwarded-For` for Railway's direct edge proxy, falling back to `r.RemoteAddr`), or `"header:<Header-Name>"` using a fixed allowlist (`CF-Connecting-IP`, `True-Client-IP`, `X-Real-IP`) for single-value proxy-overwritten headers. Reject unknown formats at startup in `Config.Validate()`.
*   **Provider parity (`local` and `google`)**: Expose `/mcp`, `/.well-known/*`, and `/oauth/*` whenever any valid provider is configured. Under `PROVIDERS=local`, `/mcp` still enforces OAuth 2.1 Bearer verification; `/oauth/authorize` lets the user authorize via the `local` (`dev@localhost`) provider without Google credentials, while `ValidateLoopbackURL` and `RequestAuthority(cfg.BaseURL)` remain active across both `web` and `mcp` routes.

### 3. Top-Level HTTP Routing and Middleware Isolation

Because `web.NewRouter` instantiates one `newLocaleRouter` per language (`en`, `id`) and applies cookie-oriented `http.NewCrossOriginProtection()` globally, shared MCP components must live **above** the locale dispatcher:

1.  **Wire composition (`cmd/app/wire.go`)**: Instantiate once at startup:
    *   `mcp.Handler` (configured with `Stateless: true` and `JSONResponse: true` via `go-sdk`),
    *   bounded auth-code replay store (`ReplayStore`),
    *   bounded pre-auth IP rate limiter (`IPLimiter`), and
    *   bounded per-user token bucket limiter (`UserLimiter`).
2.  **Machine routes mounted on a top-level chi router before `web.NewRouter`**:
    *   `GET /.well-known/oauth-protected-resource`
    *   `GET /.well-known/oauth-protected-resource/mcp`
    *   `GET /.well-known/oauth-authorization-server`
    *   `POST /oauth/register`
    *   `POST /oauth/token`
    *   `POST /mcp`, plus explicit `405 Method Not Allowed` with `Allow: POST` on `GET /mcp` and `DELETE /mcp` (disabling long-lived server-initiated SSE streams and explicit session termination within the existing 30s handler / 35s `WriteTimeout` envelope).
    *   Apply `SecurityHeaders`, HTTPS `StrictTransportSecurity`, `middleware.RequestID`, query-free `webMiddleware.RequestLog`, JSON `Recoverer`, `middleware.Timeout(30 * time.Second)`, and `X-Robots-Tag: noindex`.
    *   Omit `http.NewCrossOriginProtection()` and browser `mj_tz` cookie middleware from these routes. On `/mcp`, validate the `Origin` header when present: requests without `Origin` (CLI, desktop, and server-to-server MCP hosts) proceed; requests carrying an `Origin` header are accepted only if it matches configured `APP_BASE_URL` and rejected with `403` otherwise to block DNS rebinding and untrusted cross-site browser calls (under `PROVIDERS=local`, this works alongside `RequestAuthority`).
3.  **Browser consent & login bridge mounted inside `web.NewRouter`** (preserving locale cookies, CSS/templates, and `CrossOriginProtection`):
    *   `GET /oauth/authorize`
    *   `POST /oauth/authorize`
    *   Update `auth.go` (`StartProviderLogin` / `CompleteProviderLogin`) so if a valid `mj_mcp_auth` pending-authorize cookie is present after sign-in completes, the browser redirects back to `/oauth/authorize` (instead of `/`) to finish the consent screen, clearing `/oauth/authorize` flow cleanly even if sign-in started on `/sign-in` via the consent prompt.

### 4. Stateless OAuth 2.1 + PKCE Protocol Design

```text
Agent (Claude/Codex/Gemini/etc.)          myjournal.ink (/mcp & /oauth/*)              Google OAuth
   |                                                |                                       |
   |-- POST /mcp (no Bearer) ---------------------->|                                       |
   |<-- 401 + WWW-Authenticate (resource_metadata) -|                                       |
   |                                                |                                       |
   |-- GET /.well-known/oauth-protected-resource -->|                                       |
   |-- GET /.well-known/oauth-authorization-server->|                                       |
   |-- POST /oauth/register (redirect_uris) ------->| (seal client metadata -> client_id)   |
   |<-- 201 {client_id, token_endpoint_auth: none} -|                                       |
   |                                                |                                       |
   |== Browser opens GET /oauth/authorize?client_id&redirect_uri&state&code_challenge&resource
   |   [No mj_session] --> store mj_mcp_auth cookie -> Google Login (/api/v1/auth/...) ---->|
   |   [Callback returns to /oauth/authorize] <---------------------------------------------|
   |   [User approves consent POST /oauth/authorize (CSRF-protected)]                       |
   |<-- 302 redirect_uri?code=<AES-GCM>&state=... --|                                       |
   |                                                |                                       |
   |-- POST /oauth/token (code + code_verifier) --->| (PKCE check + consume jti + valid?)   |
   |<-- 200 {access_token(1h), refresh_token(30d)} -|                                       |
   |                                                |                                       |
   |-- POST /mcp (Authorization: Bearer <access>) ->| (per-user bucket -> google.Authorize) |
   |<-- 200 JSON-RPC result ------------------------|                                       |
```

#### Purpose-Bound AES-GCM Codec (`internal/driven/session`)

Reuse `encode`/`decode` in `internal/driven/session/session.go` with distinct, versioned AAD strings so credentials cannot cross contexts:

| Artifact | AAD Tag | Contents | Max Age | Notes |
| --- | --- | --- | --- | --- |
| Registered Client (`client_id`) | `mcp-dcr:v1` | `ClientName` (<= 64B), `RedirectURIs` (<= 4), `IssuedAt` | 90 days (re-register seamlessly) | Validated at DCR & `/oauth/authorize`; compact enough for URL query strings (<= 1,024 chars). |
| Pending Authorize Cookie (`mj_mcp_auth`) | `mcp-auth-tx:v1` | `ClientID`, `RedirectURI`, `State`, `CodeChallenge`, `Resource`, `IssuedAt` | 10 minutes (`LoginLifetime`) | `HttpOnly`, `SameSite=Lax`, `Path=/`, `Secure` in prod; cleared on consent submit/cancel. |
| Authorization Code (`code`) | `mcp-code:v1` | `ID` (`jti`, 16B random), `Session`, `ClientID`, `RedirectURI`, `CodeChallenge`, `Resource`, `ExpiresAt` | 60 seconds | Single-use enforced via bounded `ReplayStore` keyed on `jti`. |
| MCP Access Token (`access_token`) | `mcp-access:v1` | `Session`, `ClientID`, `Resource`, `ExpiresAt` | `min(now + 1h, Session.IssuedAt + 30d)` | Checked for valid AAD, `!now.After(ExpiresAt)`, `Session.ValidAt(now)`, and active `ProviderID`. |
| MCP Refresh Token (`refresh_token`) | `mcp-refresh:v1` | `Session`, `ClientID`, `Resource` | `Session.IssuedAt + 30d` (never extended) | Exchanged on `/oauth/token` after verifying `Session.ValidAt(now)` and validating the underlying provider grant (rejecting revoked Google grants or disconnected cutoffs). |

#### Endpoint Rules & Security Invariants

*   **Protected Resource & Authorization Server Metadata**: Canonical issuer and endpoints derive solely from startup `APP_BASE_URL` (never request `Host` or forwarded headers). Advertise `authorization_code` and `refresh_token` grant types, `code_challenge_methods_supported: ["S256"]`, `token_endpoint_auth_methods_supported: ["none"]`, and `resource` matching `<APP_BASE_URL>/mcp`.
*   **Dynamic Client Registration (`POST /oauth/register`)**:
    *   Reject `grant_types` not supported or `token_endpoint_auth_method` other than `"none"`.
    *   Validate every `redirect_uri`: allow only `https://<non-ip-host>/...` or exact loopback HTTP (`http://127.0.0.1[:port]/...`, `http://localhost[:port]/...`, `http://[::1][:port]/...`); reject IP literals over HTTPS, userinfo, and `#fragments`.
    *   Cap `client_name` to 64 UTF-8 bytes and `redirect_uris` to 4 entries; enforce a 16 KiB body limit.
*   **Consent Screen (`GET/POST /oauth/authorize`)**:
    *   Verify `client_id` decryption, exact byte-for-byte `redirect_uri` membership, `response_type=code`, `code_challenge_method=S256`, non-empty `code_challenge`, `state`, and `resource == <APP_BASE_URL>/mcp`. Do **not** auto-redirect to an unvalidated `redirect_uri` on parameter errors; render a safe `no-store` error page instead.
    *   If the browser has no valid `mj_session` cookie (or provider in session is revoked), seal the pending request in `mj_mcp_auth` and show the existing sign-in choices (Google Sign-In and/or Local dev login).
    *   Once signed in, render a localized (`en`/`id`) `no-store` `noindex` consent page displaying the signed-in `AccountEmail`, `client_name`, exact `redirect_uri` scheme + host/port, requested `myjournal.ink/mcp` access (read, create, edit, and trash journal entries), and explicit disclosure that Web Disconnect revokes all sessions together while Web Logout leaves MCP tokens active.
    *   On Approve (`POST` protected by `CrossOriginProtection`), generate a 16-byte random `jti`, issue the 60s encrypted `code`, clear `mj_mcp_auth`, and `302` redirect to `redirect_uri` with `code` and `state`. On Deny, clear `mj_mcp_auth` and redirect with `error=access_denied` and `state`.
*   **Single-Use Auth Code Replay Store**:
    *   Bounded in-memory map (`map[string]time.Time`, capacity 4,096) storing consumed `jti -> expiresAt`.
    *   Before inserting on `/oauth/token`, purge expired entries; if still at capacity, fail closed with HTTP `503` (`temporarily_unavailable`). Accepts the single-replica deployment-overlap limit within the 60s window.
*   **Token Endpoint (`POST /oauth/token`)**:
    *   Returns `Cache-Control: no-store` and `Pragma: no-cache`, RFC 6749 JSON errors, and validates `application/x-www-form-urlencoded` within 16 KiB.
    *   On `grant_type=refresh_token`: verifies `Session.ValidAt(now)` and runs provider refresh/revocation validation via `ServiceFactory` (or `Provider.Store`) before minting a new 1-hour `access_token` and `refresh_token`, so disconnected or Google-revoked users cannot mint new access tokens.

### 5. MCP Server Tools and Request Contracts

Built with `github.com/modelcontextprotocol/go-sdk/mcp`, served over `POST /mcp` (`Stateless: true`, `JSONResponse: true`), with request bodies capped at `1 MiB` (`1048576` bytes) and validated against unpaired UTF-16 surrogates (matching `internal/driver/web/handler/entries.go`).

| Tool Name | Annotations | Inputs | Behavior & Output |
| --- | --- | --- | --- |
| `list_entries` | `readOnlyHint: true`, `idempotentHint: true`, `openWorldHint: false` | `page` (int, default `1`, `1..10000`), `size` (int, default `10`, `1..100`), `timezone` (optional IANA string, fallback UTC) | Calls `Service.ListEntries`; returns `{page, page_size, has_next, entries: [{date, preview}]}`. |
| `get_calendar` | `readOnlyHint: true`, `idempotentHint: true`, `openWorldHint: false` | `month` (optional `YYYY-MM`, defaults to current month in resolved `timezone`), `timezone` (optional IANA string, fallback UTC) | Calls `Service.Month`; extracts days where `HasEntry == true` into compact JSON `{year, month, today, dates_with_entries: ["YYYY-MM-DD", ...]}`. |
| `get_entry` | `readOnlyHint: true`, `idempotentHint: true`, `openWorldHint: false` | `date` (`YYYY-MM-DD`), `fresh` (optional bool, default `false`), `timezone` (optional IANA string, fallback UTC) | Validates non-future date against resolved `timezone`. Calls `OpenFresh` if `fresh: true`, else `Open`. Returns `{date, exists, text, version}`. |
| `save_entry` | `readOnlyHint: false`, `destructiveHint: true`, `idempotentHint: true`, `openWorldHint: false` | `date` (`YYYY-MM-DD`), `text` (string, plain UTF-8/LF), `base_version` (optional string), `timezone` (optional IANA string, fallback UTC) | Validates non-future date and UTF-8. If `base_version` is provided, calls `Service.Save(ctx, date, text, *base_version)`. If `base_version` is omitted, reads `OpenFresh(ctx, date)` and calls `Service.Save(ctx, date, text, current.Version)`, retrying read-fresh-then-save once on `ErrConflict`. Tool description explicitly states `text` replaces the entire day's entry. Returns `{date, exists, text, version}`. |
| `delete_entry` | `readOnlyHint: false`, `destructiveHint: true`, `idempotentHint: false`, `openWorldHint: false` | `date` (`YYYY-MM-DD`), `timezone` (optional IANA string, fallback UTC) | Validates non-future date; calls `Service.Delete` to move entry to Trash (returns tool error on `ErrNotFound`). |

All tool calls resolve `timezone` via `journal.ParseTimeZone` (oversized/invalid/`Local` inputs fall back to `UTC`, matching web rules) and attach it with `journal.WithTimeZone`. Domain errors (`ErrFutureDate`, `ErrInvalidDate`, `ErrInvalidText`, `ErrInvalidPagination`, `ErrNotFound`, `ErrConflict`) return MCP tool execution errors (`isError: true`) with plain descriptions without leaking internal provider error payloads; `ErrAuthRequired` maps to HTTP `401` with `WWW-Authenticate` when raised before/during authorization.

### 6. Bounded Rate Limiting and Logging Hygiene

*   **Per-user token bucket (`/mcp`)**: Implemented using `golang.org/x/time/rate.Limiter` inside a mutex-guarded bounded map (`MaxEntries = 4096`, `IdleTTL = 15m`), keyed by `providerID + ":" + accountID` (never raw tokens or emails). Default steady rate `2 req/s` with `burst = 12` allows legitimate agent multi-entry lookups while throttling loops with HTTP `429 Too Many Requests` and `Retry-After` (rounded up seconds). When inserting a new key at capacity, expired idle entries are purged first, and the oldest-idle entry is evicted if still full.
*   **Pre-auth IP token bucket (`/oauth/*`)**: Same bounded `golang.org/x/time/rate` structure (`MaxEntries = 4096`, `IdleTTL = 15m`), keyed by caller IP resolved per `PROXY_IP_SOURCE` (and backed by a global limiter cap when `PROXY_IP_SOURCE=none`), enforcing stricter limits (e.g., `0.5 req/s`, `burst = 10` on `/oauth/register` and `/oauth/token`).
*   **Log sanitization**: Request logs emit only method, query-free path, status, duration, and `request_id`. Never log `Authorization` headers, OAuth query/form fields (`code`, `state`, `code_verifier`, `refresh_token`, `client_id`), account emails, or JSON-RPC bodies/entry text.

### 7. Public Documentation Updates

Update localized `en.json` and `id.json` catalog messages, `/help`, `/privacy`, `/terms`, `docs/development/requirements.md`, `docs/development/architecture.md`, and `docs/development/testing.md` so users understand that connecting an external AI agent via MCP explicitly authorizes that agent to read, write, and trash entries on their Google Drive, and that Web Disconnect revokes all browser and MCP sessions together while Web Logout leaves MCP tokens active until disconnect or expiry.

--------------------------------------------------------------------------------

## Alternatives Considered

### Alternative A: Manual Bearer Token / API Key in `/settings`

*   **Pros**: Avoids building OAuth 2.1 metadata discovery, Dynamic Client Registration, consent UI, and token exchange endpoints.
*   **Cons**: Fails in web-hosted MCP clients (such as Claude.ai) that require browser OAuth 2.1 rather than static headers, and encourages storing long-lived encrypted Google refresh credentials in plaintext local agent configuration files without per-client revocation.
*   **Reason for Rejection**: OAuth 2.1 matches standard client support across Claude, Codex, Gemini, Antigravity, and OpenCode while keeping user authorization explicit.

### Alternative B: Direct Google OAuth as the MCP Authorization Server

*   **Pros**: Avoids minting or verifying OAuth tokens on `myjournal.ink`.
*   **Cons**: Google's OAuth endpoints do not support MCP Dynamic Client Registration or RFC 8707 `resource` indicators cleanly for third-party MCP clients, breaking out-of-the-box setup across target agents.
*   **Reason for Rejection**: Incompatible with standard remote MCP client onboarding.

### Alternative C: Second Google OAuth Callback URI for MCP

*   **Pros**: Separates browser web login callbacks from MCP OAuth callbacks.
*   **Cons**: Requires modifying the production Web client callback list in Google Console and duplicates Google OAuth token/ID-token exchange handling.
*   **Reason for Rejection**: Reusing `/api/v1/auth/google/callback` via a short-lived encrypted `mj_mcp_auth` return cookie preserves the verified Google Console setup and works identically with `PROVIDERS=local`.

### Alternative D: Adding a Database or Redis for OAuth State and Per-Client Revocation

*   **Pros**: Enables individual per-client token revocation, server-side client registries, and cross-instance auth-code replay protection.
*   **Cons**: Breaks `myjournal-app`'s core database-free Google Drive bridge design and introduces credential-store operations, backups, and migration complexity.
*   **Reason for Rejection**: Contradicts the database-free architectural constraint (`requirements.md` and `architecture.md`).

### Alternative E: Minimal Stdlib JSON-RPC 2.0 Handler and Custom Stdlib Token Bucket

*   **Pros**: Introduces zero new entries in `go.mod` and leaves `.golangci.yml` Depguard rules unchanged.
*   **Cons**: Forces manual maintenance of MCP Streamable HTTP framing and protocol version negotiation instead of tracking upstream MCP SDK behavior, and reimplements a standard token bucket primitive.
*   **Reason for Rejection**: Using `github.com/modelcontextprotocol/go-sdk/mcp` and `golang.org/x/time/rate` scoped strictly to `internal/driver/mcp` via a dedicated Depguard rule preserves hexagonal boundaries while using maintained standard libraries.

### Alternative F: Single 30-Day MCP Access Token Without Refresh Tokens

*   **Pros**: Removes the `grant_type=refresh_token` branch on `/oauth/token`.
*   **Cons**: Any leaked Bearer token remains usable for the full 30-day session lifetime instead of expiring after 1 hour.
*   **Reason for Rejection**: Pairing 1-hour encrypted access tokens with 30-day refresh tokens (capped at `Session.IssuedAt + 30d`) reduces token-leak exposure while remaining stateless.

### Alternative G: Hardcoding Proxy IP Extraction or Disabling Local Provider MCP

*   **Pros**: Requires no new `PROXY_IP_SOURCE` startup flag or local-mode OAuth wiring.
*   **Cons**: Relying solely on `r.RemoteAddr` behind Railway collapses pre-auth `/oauth/*` rate limits into a shared proxy bucket; restricting `/mcp` to `PROVIDERS=google` prevents local agent testing and Playwright/CI coverage without Google credentials.
*   **Reason for Rejection**: Explicit `PROXY_IP_SOURCE` validation and full OAuth 2.1 support over the `local` dev account maintain startup transparency and local testability.

--------------------------------------------------------------------------------

## Non-Functional Requirements

*   **Security & Privacy**:
    *   Enforce strict versioned AES-GCM AAD tags across every artifact (`mcp-dcr:v1`, `mcp-auth-tx:v1`, `mcp-code:v1`, `mcp-access:v1`, `mcp-refresh:v1`) so browser cookies and MCP credentials are never interchangeable.
    *   Restrict DCR `redirect_uri` values to `https://` non-IP hosts or exact loopback HTTP (`127.0.0.1`, `localhost`, `[::1]`) and validate `Origin` on `/mcp` requests to prevent open-redirect phishing and DNS rebinding.
    *   Enforce 1 MiB body limits and unpaired UTF-16 surrogate rejection on `/mcp`; exclude tokens, codes, verifiers, account claims, and journal content from all logs.
*   **Performance & Latency**:
    *   Keep `POST /mcp` stateless JSON-response-only within existing 30s handler and 35s HTTP write deadlines (`GET /mcp` and `DELETE /mcp` return `405`).
    *   Bound memory for `ReplayStore` and both `golang.org/x/time/rate` limiter maps at 4,096 entries with idle/expiry cleanup so one Railway replica (512 MiB-class constraints) cannot experience unbounded heap growth.
    *   Expect one Google token-endpoint validation roundtrip per authenticated MCP tool call (`google.Store.Authorize`), mitigated for bursty agent loops by the per-user token bucket (2 req/s, burst 12) and two-minute entry caching.
*   **Rollout & Rollback**:
    *   Additive routes (`/.well-known/*`, `/oauth/*`, `/mcp`) require no database migrations or Google Console changes; rolling back via a prior GitHub Release cleanly disables MCP endpoints while preserving browser sessions and Drive files.
    *   Deploying requires configuring `PROXY_IP_SOURCE=rightmost-xff` on Railway so pre-auth IP rate limiting isolates individual client IPs behind Railway's edge proxy.

--------------------------------------------------------------------------------

## Detailed Implementation Plan

### Target Files to Create/Modify

#### 1. `go.mod` and `go.sum` (Modify)
*   **Type / Scope**: Go module dependencies.
*   **Proposed Changes**: Add `github.com/modelcontextprotocol/go-sdk` (for `mcp` Streamable HTTP server/tool registration) and `golang.org/x/time` (for `rate.Limiter`) while preserving Go 1.27.4 and existing dependencies.

#### 2. `.golangci.yml` (Modify)
*   **Type / Scope**: Linter and Depguard architecture boundaries.
*   **Proposed Changes**: Add a `driving-mcp` rule scoped strictly to `**/internal/driver/mcp/**.go` with `list-mode: strict`, allowing `$gostd`, `cloud.google.com/go/civil`, `github.com/go-chi/chi/v5`, `github.com/modelcontextprotocol/go-sdk/...`, `golang.org/x/time/rate`, `myjournal-app/internal/core`, `myjournal-app/internal/driver/mcp`, and `myjournal-app/internal/driver/web/middleware`. Keep `driving-side` for `internal/driver/web/**` closed to MCP SDK and `x/time/rate`.

#### 3. `.mockery.yml` (Modify)
*   **Type / Scope**: Generated test-mock configuration.
*   **Proposed Changes**: Register the new consumer-owned interfaces in `internal/driver/mcp` (`Codec`, `JournalService`, `ProviderValidator`, `ReplayStore`) and any new codec interface in `internal/driver/web/authsession` so Mockery v3.8.1 generates deterministic `mock_*_test.go` fixtures.

#### 4. `internal/config/config.go`, `internal/config/config_test.go`, and `.env.example` (Modify)
*   **Type / Scope**: Startup environment parsing, validation, and sample config.
*   **Proposed Changes**: Add `ProxyIPSource string` (`PROXY_IP_SOURCE`, defaulting to `"none"`) to `config.Config`. Validate allowed values in `Config.Validate()` (`""`, `"none"`, `"rightmost-xff"`, `"header:CF-Connecting-IP"`, `"header:True-Client-IP"`, `"header:X-Real-IP"`), returning a startup error on unrecognized values. Document `PROXY_IP_SOURCE=none` in `.env.example` and cover valid/invalid cases in `config_test.go`.

#### 5. `internal/core/journal/timezone.go` and `internal/core/journal/timezone_test.go` (Modify)
*   **Type / Scope**: Core timezone parsing rule.
*   **Proposed Changes**: Export `ParseTimeZone(name string) *time.Location` enforcing existing web rules (rejecting empty, `>128`-byte, `"Local"`, and invalid IANA names with `time.UTC` fallback) so `web/middleware` and `driver/mcp` enforce identical date boundaries without duplicating logic.

#### 6. `internal/driver/web/middleware/timezone.go` (Modify)
*   **Type / Scope**: HTTP middleware cleanup.
*   **Proposed Changes**: Replace inline cookie location validation with `journal.ParseTimeZone` after URL-unescaping `mj_tz`.

#### 7. `internal/core/connection/mcp.go` and `internal/core/connection/mcp_test.go` (Create)
*   **Type / Scope**: Pure domain models and OAuth invariants for MCP connections.
*   **Proposed Changes**: Define pure data structs and validation helpers (`MCPClient`, `MCPAuthorizeTx`, `MCPAuthCode`, `MCPAccessToken`, `MCPRefreshToken`, `ValidateRedirectURI`, `VerifyPKCES256`, `BoundAccessExpiry`, and `BoundRefreshExpiry`) enforcing <= 64-byte `client_name`, <= 4 validated `https://` (non-IP-literal) or exact loopback `http://` redirect URIs (no fragments or userinfo), `S256` PKCE verification, and fixed `Session.IssuedAt + 30d` session caps.

#### 8. `internal/driven/session/mcp.go`, `internal/driven/session/codec.go`, and `internal/driven/session/mcp_test.go` (Create/Modify)
*   **Type / Scope**: Purpose-bound AES-GCM credential serialization.
*   **Proposed Changes**: Reuse `encode` and `decode` with distinct versioned AAD tags (`mcp-dcr:v1`, `mcp-auth-tx:v1`, `mcp-code:v1`, `mcp-access:v1`, `mcp-refresh:v1`) via typed methods on `session.Codec` (`EncodeMCPClient` / `DecodeMCPClient`, `EncodeMCPAuthorizeTx` / `DecodeMCPAuthorizeTx`, `EncodeMCPAuthCode` / `DecodeMCPAuthCode`, `EncodeMCPAccessToken` / `DecodeMCPAccessToken`, `EncodeMCPRefreshToken` / `DecodeMCPRefreshToken`). Verify cross-purpose token rejection and tampering in `mcp_test.go`.

#### 9. `internal/driver/mcp/ports.go` and generated `mock_*_test.go` (Create)
*   **Type / Scope**: Consumer-owned hexagonal ports for the MCP driving adapter.
*   **Proposed Changes**: Define `Codec`, `JournalService`, `ServiceFactory`, `ProviderValidator`, and `ReplayStore` interfaces consumed by the MCP and OAuth handlers, keeping `internal/driver/mcp` decoupled from `internal/driven/**` and `internal/config`.

#### 10. `internal/driver/mcp/replay.go` and `internal/driver/mcp/replay_test.go` (Create)
*   **Type / Scope**: Bounded single-use OAuth authorization code store.
*   **Proposed Changes**: Implement a mutex-guarded in-memory `ReplayStore` (`MaxEntries = 4096`) mapping consumed `jti -> expiresAt`. Purge expired entries before accepting inserts; fail closed with an error mapping to HTTP `503` if still at capacity. Verify single-use consumption, expiry eviction, capacity bounds, and concurrent safety in `replay_test.go`.

#### 11. `internal/driver/mcp/ratelimit.go` and `internal/driver/mcp/ratelimit_test.go` (Create)
*   **Type / Scope**: Bounded per-user and pre-auth IP token bucket limiters.
*   **Proposed Changes**: Implement a bounded evicting map (`MaxEntries = 4096`, `IdleTTL = 15m`) wrapping `golang.org/x/time/rate.Limiter` (purging expired entries then evicting the oldest-idle entry at cap). Provide per-user limiting on `providerID + ":" + accountID` (`2 req/s`, `burst = 12`) and pre-auth IP limiting (`0.5 req/s`, `burst = 10`) using an injected caller-IP resolver derived from `PROXY_IP_SOURCE` (plus a global cap when `none`). Return HTTP `429` with `Retry-After`.

#### 12. `internal/driver/mcp/oauth.go` and `internal/driver/mcp/oauth_test.go` (Create)
*   **Type / Scope**: Stateless OAuth 2.1 metadata, DCR, and token handlers.
*   **Proposed Changes**: Serve `/.well-known/oauth-protected-resource`, `/.well-known/oauth-protected-resource/mcp`, and `/.well-known/oauth-authorization-server` using startup `APP_BASE_URL`; handle `POST /oauth/register` (16 KiB body limit, `token_endpoint_auth_method == "none"`, `ValidateRedirectURI`, sealed `client_id`); handle `POST /oauth/token` (16 KiB form limit, `Cache-Control: no-store`, `grant_type=authorization_code` with PKCE `S256` + `ReplayStore.Consume` + `client_id`/`redirect_uri`/`resource` matching, and `grant_type=refresh_token` validating `Session.ValidAt(now)` and active provider/revocation status via `ProviderValidator` before issuing rotated 1h `access_token` and 30d `refresh_token`).

#### 13. `internal/driver/mcp/unicode.go`, `internal/driver/mcp/tools.go`, `internal/driver/mcp/server.go`, `internal/driver/mcp/router.go`, and tests (`tools_test.go`, `server_test.go`, `router_test.go`) (Create)
*   **Type / Scope**: Streamable HTTP MCP transport, middleware, and journal tool handlers.
*   **Proposed Changes**: Configure `go-sdk/mcp.Server` with `list_entries`, `get_calendar`, `get_entry`, `save_entry`, and `delete_entry` plus specified tool annotations. Enforce optional IANA `timezone` resolution via `journal.ParseTimeZone` + `journal.WithTimeZone`, `base_version`-optional `save_entry` (`OpenFresh` + `Save` with 1 retry on `ErrConflict` when omitted; direct `Save` when provided), compact `dates_with_entries` calendar output, 1 MiB body limit, and unpaired UTF-16 surrogate validation in `unicode.go`. Mount `NewStreamableHTTPHandler(..., Stateless: true, JSONResponse: true)` behind `Origin` check, Bearer auth middleware (`401` + RFC 9728 `WWW-Authenticate`), and per-user rate limiting; reject `GET /mcp` and `DELETE /mcp` with `405` (`Allow: POST`). Wrap routes in `SecurityHeaders`, HTTPS `StrictTransportSecurity`, `RequestID`, query-free `RequestLog`, JSON `Recoverer`, `Timeout(30s)`, and `X-Robots-Tag: noindex`, delegating all other paths to `webHandler`.

#### 14. `internal/driver/web/authsession/session.go`, `internal/driver/web/handler/auth.go`, `internal/driver/web/oauth_authorize.go`, `internal/driver/web/oauth_authorize_test.go`, `internal/driver/web/router.go`, `internal/driver/web/render.go`, and `internal/driver/web/options.go` (Create/Modify)
*   **Type / Scope**: Localized consent screen and existing login flow bridge.
*   **Proposed Changes**: Define `MCPAuthCookieName = "mj_mcp_auth"` and consumer-owned `MCPAuthorizeCodec` interface in `authsession`. Update `handler/auth.go` (`CompleteProviderLogin`) to redirect back to `/oauth/authorize` when a valid `mj_mcp_auth` cookie is present. Add `GET /oauth/authorize` and CSRF-protected `POST /oauth/authorize` in `web` to validate incoming OAuth parameters (`client_id`, exact `redirect_uri`, `S256` PKCE, `resource`, `state`), store `mj_mcp_auth` and show sign-in options (`google` / `local`) when unauthenticated, render localized consent details (`AccountEmail`, `ClientName`, redirect scheme/host/port, capabilities, Disconnect vs. Logout notice) when signed in, and mint a 60s encrypted auth `code` on approval (or `access_denied` redirect on denial). Wire the MCP authorize codec through `web.Options` while pre-auth IP rate limiting wraps `/oauth/authorize` at the top-level `mcp.NewRouter`.

#### 15. `assets/templates/pages/oauth_consent.html`, `assets/templates/pages/{help,privacy,terms}.html`, `assets/locales/{en,id}.json`, and `assets/static/css/app.css` (Create/Modify)
*   **Type / Scope**: Consent UI markup, EN/ID locale catalogs, styling, and public legal/help disclosures.
*   **Proposed Changes**: Create `oauth_consent.html` reusing `base.html` and existing card/button classes for light/dark themes and mobile/desktop parity. Add flat `oauthConsent.*` keys and public MCP disclosure copy (`help.*`, `privacy.*`, `terms.*`) to both `en.json` and `id.json`. Add minimal card-detail styling in `app.css` only if existing layout utilities cannot format client/redirect metadata cleanly.

#### 16. `cmd/app/wire.go` and `cmd/app/wire_gen.go` (Modify/Regenerate)
*   **Type / Scope**: Composition root and Wire code generation.
*   **Proposed Changes**: Provide singletons for `session.Codec` (bound to `authsession.Codec`, `authsession.MCPAuthorizeCodec`, and `mcp.Codec`), `mcp.ReplayStore`, `mcp.IPLimiter` (configured with `PROXY_IP_SOURCE`), `mcp.UserLimiter`, `mcp.ProviderValidator`, and `mcp.Handler`; wrap `web.NewRouter` inside `mcp.NewRouter` before `newHTTPServer` applies `RequestAuthority`. Regenerate `wire_gen.go` via `make generate-wire`.

#### 17. `cmd/app/mcp_composition_test.go`, `scripts/shell/check-architecture.sh`, `specs/myjournal-e2e.md`, and `tests/e2e/mcp-oauth.spec.ts` (Create/Modify)
*   **Type / Scope**: End-to-end wiring tests, Depguard boundary probes, and browser E2E coverage.
*   **Proposed Changes**: Add composition tests verifying cross-purpose cookie/token rejection, full OAuth 2.1 + PKCE -> `/mcp` tool calls against local storage, replay denial, `429` throttling, `Origin` denial, and `RequestAuthority`. Extend `check-architecture.sh` probes confirming `web` cannot import `go-sdk` or `x/time/rate` and `mcp` cannot import `driven/**` or `config`. Add E2E browser scenario testing `/oauth/authorize` sign-in + consent redirect under `PROVIDERS=local`.

#### 18. `docs/development/{requirements.md,architecture.md,testing.md,operations.md,status.md}` (Modify)
*   **Type / Scope**: Project documentation alignment.
*   **Proposed Changes**: Update product scope and recovery/auth contracts in `requirements.md`, document `internal/driver/mcp` boundaries and AAD artifacts in `architecture.md`, document `PROXY_IP_SOURCE` setup in `operations.md`, and add MCP verification steps in `testing.md` and `status.md`.

### Verification Plan

*   **Code Generation**: Run `make generate` (`wire ./...` and `mockery`) and verify zero unregenerated diffs.
*   **Static Analysis & Formatting**: Run `make fmt lint` (golangci-lint v2.14.0, verifying Depguard passes with the new `driving-mcp` rule) and `git diff --check`.
*   **Architecture Boundaries**: Run `make test-architecture` separately and confirm all `check-architecture.sh` Depguard canary probes pass.
*   **Unit, Race & Composition Tests**: Run `make test` (`go test -coverprofile=coverage.out ./...` plus `make test-js`) and `go test -race ./...` covering OAuth PKCE/DCR/replay/refresh limits, rate-limiter eviction bounds, all 5 MCP tools, timezone/Unicode/1 MiB rules, and `en.json`/`id.json` catalog parity.
*   **Browser End-to-End Suite**: Run `make test-e2e` (Chromium, Firefox, WebKit) verifying the localized `/oauth/authorize` sign-in and consent flow under `PROVIDERS=local`.

--------------------------------------------------------------------------------

*Drafted with EGM*
