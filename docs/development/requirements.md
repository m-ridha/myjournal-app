# Product requirements

myjournal is a quiet, online-only app for one plain-text entry per day. Production bridges to the user's Google Drive; local filesystem storage is a development exception. This guide owns product requirements; implementation choices are in [architecture](architecture.md).

## Entries and dates

- Store UTF-8 plain text with LF endings, without JSON wrappers, body metadata or rich-text rendering. Keep long text, emoji and line breaks readable.
- Past dates remain editable without a cutoff; future dates are rejected. Resolve URL-encoded IANA `mj_tz` once per request; missing, invalid, oversized or Local values fall back to UTC. Pages, calendar and future validation share the resolved location and injected clock, with embedded tzdata.
- Canonicalize default editor URLs to an explicit date. Correct stale timezone cookies before editing without reload loops when storage is blocked. Selected dates never shift at midnight; the loaded page's today marker is a snapshot until navigation/reload.
- Entries shows the latest 10 entries; Retry requests only API page 1 with the configured recent-entry limit. Calendar navigates older notes. Previews start at the first meaningful line after leading whitespace.
- Trash requires confirmation. A confirmed DELETE locks mutations until acknowledgement; only a 204 clears this tab/date backup. Ambiguous/failed trash retains text as unverified, and blur autosave must not preempt explicit actions.

## Editor and recovery

- The editor starts empty, with no sample text or placeholder, read-only and Save disabled until a valid GET. Failed loads offer Retry. Never clear text after a failed load/save, 401, conflict or ambiguous acknowledgement.
- Typing remains enabled during PUT. Only the acknowledged snapshot becomes clean; subsequent edits remain dirty and use the returned version. Save feedback says Saved, returning to neutral grey on editing.
- Autosave uses five-second idle debounce, suppresses unchanged content and permits one request in flight. Follow-up saves use acknowledged versions. Failures pause automatic writes until manual success or explicit conflict resolution. Blur/hidden/page-hide flushing is best effort and never clears unacknowledged backups.
- Account/date-scoped `mj-draft:v3` sessionStorage backups are independent per tab, survive reload/same-tab navigation and may expire when the tab closes. Scope excludes account labels and credentials. Empty/whitespace edits are drafts. Storage failures must not falsely claim backup success; advise keeping the page open or copying text.
- Legacy v2 recovery is limited to the current account/date, requires explicit review, retains known base versions and removes the old copy only after successful backup migration. Date-only backups have no trustworthy account ownership and must never be offered or loaded for recovery. Recovered/migrated drafts and Keep both output wait for editing or Save before autosave.
- Manual retry after a failed save reads fresh current content first. An exact snapshot match can acknowledge without PUT; differing content retains the original conditional version. Failed verification keeps text and paused autosave. Later typing and sign-out guards remain protected.
- Conflict actions: Keep mine reads latest then conditionally saves; Load the other version confirms replacement and makes no PUT; Keep both appends saved text below local text for review. Further external changes can conflict again. Reconciliation establishes current content, not the historical outcome of an ambiguous write or atomic external-writer protection.

## Authentication and cleanup

Protected browser 401 responses show the shared sign-in-again banner and a new-tab `/sign-in` link. Preserve text/backups, pause autosave and require explicit retry after reconnecting to the same account. Expiry never means successful logout. Editor/settings requests send X-Myjournal-Account; HTTP rejects a scope mismatch before invoking services, preventing silent account switching.

Logout must succeed before deleting drafts or notifying other tabs. Failure preserves recovery and editor usability. Post-logout cleanup failure shows a truthful signed-out message and offers cleanup-only retry. Preserve other accounts and theme preferences. Suspended tabs and blocked browser storage limit cross-tab notification; do not promise immediate cleanup everywhere.

Settings Disconnect revokes the provider connection before clearing the session and reuses acknowledged sign-out cleanup. Failures retain session/drafts; cleanup-only retry never repeats revocation. Local disconnect preserves saved files. Sign out alone neither revokes Google access nor deletes saved entries; when remote MCP access is authorized, Web Disconnect revokes browser and MCP sessions together whereas Web Sign out clears only the browser session and leaves active MCP tokens usable until expiry or disconnect.

## Remote MCP access

- Optional user-authorized remote MCP access is served at `/mcp` (`POST /mcp` stateless Streamable HTTP JSON responses; `GET /mcp` and `DELETE /mcp` return `405 Method Not Allowed`).
- Authenticate MCP clients exclusively via OAuth 2.1 + PKCE (`S256`) using the configured provider sign-in (`google` with existing `openid`, `email`, `profile`, and `drive.file` scopes, or `local` in development). Do not add manual API keys or copy-paste Bearer tokens in Settings, and do not fetch external Client ID Metadata Documents (CIMD).
- The consent screen explicitly names the client, exact redirect scheme/host, signed-in account, granted capabilities (read, create, edit, and trash journal entries), and the Web Disconnect vs. Web Sign out revocation rule.
- Expose only the five journal tools: `list_entries`, `get_calendar` (returning compact `dates_with_entries`), `get_entry`, `save_entry`, and `delete_entry`. Keep Settings, Sign out, and Disconnect web-only.
- Preserve plain UTF-8/LF text, unpaired UTF-16 surrogate rejection, the 1 MiB request cap, and past/present date validation. Date-sensitive tools accept an optional IANA `timezone` input resolved with the same fallback-to-UTC rules as `mj_tz`.
- `save_entry` replaces the full entry for that date and marks `destructiveHint: true`; `base_version` is optional (omitting it reads fresh first and saves against the observed version with one conflict retry, while supplying it enforces caller optimistic concurrency). `delete_entry` also marks `destructiveHint: true` as a host hint before moving an entry to Trash; confirmation behavior depends on the MCP host.

## Interface and accessibility

- Preserve the existing quiet, restrained visual style across new and updated features: consistent font family, type hierarchy, line height, spacing rhythm, rounded corners, borders, surfaces, icons and button states. Use the shared theme colors and established component patterns.
- Cards at the same layout level must align with neighboring cards and use the same outer width and page gutters. If prose needs a narrower reading measure, constrain the text inside the card rather than narrowing the outer card. Preserve intentional existing layouts, such as feature-card grids and standalone reading pages; do not make every component the same width.
- Header: brand, centered Write/Entries/Calendar, theme toggle, globe-and-EN/ID language picker, always-visible Settings gear and Help. Privacy is linked from Help. Settings/preferences are public; account data and sign-out/disconnect require a valid session. Help, Privacy, Terms and the OAuth consent page disclose optional MCP access and its revocation behavior in both English and Bahasa Indonesia.
- English is default; English/Bahasa Indonesia selection persists after sign-out in a browser preference cookie. Locale JSON uses flat dotted keys; templates use t and scripts data-messages. Dates, account labels and user text are runtime data.
- Theme follows device changes until the user explicitly chooses via the header, respects saved choices across reloads and tabs, syncs `<meta name="color-scheme">` and cross-tab `storage` events, and resumes following device changes when toggled back to match the OS theme. Do not restore Appearance controls in Settings.
- Footer independently centers Built for quiet writing.; wide screens place build version and fixed 2026 GitHub copyright at the right, narrow screens stack details on a centered second line. Local builds omit the version.
- Use a localized skip-to-main-content link, visible keyboard focus (`@media (forced-colors: active)` outline fallback on the editor field), live-region feedback, disabled semantics, adequate touch targets, WCAG AA contrast, reduced-motion support and 200% zoom. Color alone cannot convey status/calendar state. Preserve narrow-screen wrapping.
- Calendar month-heading controls open localized 12-month/12-year grids without entry indicators or data requests while browsing. Disable future choices/next-month at request-resolved today, preserve year-one bounds, keyboard/focus dismissal, and latest-request-only rendering including failures.
- No third-party page requests, remote fonts, trackers or CDN assets. Journal text is never trusted as HTML.

Public informational pages must be discoverable in English and Bahasa Indonesia through explicit language URLs and ordinary links, without requiring JavaScript or cookies. Preserve saved language preferences and the signed-in homepage editor. Search metadata must describe actual product behavior without fabricated reviews, privacy guarantees, or offline capabilities. See [public discovery architecture](architecture.md#public-search-discovery) for URL and indexing policy.

## Quality targets

Target at least 85% coverage for each maintained production function; generated bodies and test support are excluded. Package-level coverage does not establish this per-function goal. Performance targets at p75 are today’s load under 1.5 seconds, manual save under 1 second and cached calendar navigation under 500 ms. These remain goals, not passed acceptance; see [status](status.md#outstanding-work).

## Scope and accepted constraints

No offline synchronization, extra storage providers, attachments, Markdown, client-side encryption, search, tags, sharing, reminders, AI summaries inside myjournal-app, native apps or journal-content analytics. No per-client MCP revocation without disconnecting the provider grant. Redis remains deferred. Sunday is the fixed calendar week start; configurability is shelved. Closed-tab draft expiry and device-toolbar coverage instead of physical-phone testing are accepted for this stage.

Google Console publication is In Production (public) with verified branding. Preserve one production replica and avoid simultaneous external editing; process/deployment overlap, non-atomic writes, token expiry and latency/revision limitations are detailed in [status](status.md).
