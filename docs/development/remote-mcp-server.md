# Remote Stateless MCP Server (`https://myjournal.ink/mcp`)

*   **Status:** Implemented

Authoritative requirements, architectural boundaries, operational procedures, and delivery limits for remote MCP access live in the main project development guides:

- [Requirements](requirements.md#remote-mcp-access): OAuth 2.1 + PKCE auth model, consent disclosure, exposed journal tools (`list_entries`, `get_calendar`, `get_entry`, `save_entry`, `delete_entry`), date/timezone rules, and non-goals.
- [Architecture](architecture.md#remote-mcp-transport-and-rate-limits): stateless purpose-bound AES-GCM tokens (`mcp-dcr:v1`, `mcp-auth-tx:v1`, `mcp-code:v1`, `mcp-access:v1`, `mcp-refresh:v1`), top-level chi routing above web middleware, replay/refresh family tracking, and bounded per-user and IP rate limiters.
- [Operations](operations.md): `PROXY_IP_SOURCE` configuration (matching the active edge proxy on Railway), release rollout checks, and rollback behavior.
- [Status](status.md): accepted technical limits and remaining live Google/Railway acceptance work.
