# Agent Instructions

## Project
Go CLI that converts OpenAPI 3.x specs into a lightweight MCP stdio navigator/executor — 3 MCP tools plus indexed endpoint `toolName` identifiers, no codegen.

## Architecture
- `cmd/mcp-openapi-proxy/main.go` — CLI entry point, env var parsing, subcommands: serve/login/logout/status
- `pkg/spec/model.go` — internal OpenAPI model types: endpoints, params, media types, security, servers
- `pkg/spec/parser.go` — OpenAPI 3.x parser (kin-openapi), validates the spec and extracts Endpoint structs
- `pkg/server/server.go` — MCP server setup, stdio transport
- `pkg/server/generator.go` — endpoint `toolName` / path sanitization helpers
- `pkg/server/navigator.go` — endpoint index plus the 3 registered MCP tools: list/describe/call
- `pkg/server/schema.go` — JSON Schema generation for the lightweight navigator tool inputs plus response helpers
- `pkg/server/runtime.go` — request serialization, auth application, HTTP execution, MCP envelope responses
- `pkg/client/client.go` — HTTP client execution, content-type aware decoding, response body limits
- `pkg/client/errors.go` — client transport/body limit errors
- `pkg/auth/provider.go` — TokenProvider interface + StaticTokenProvider
- `pkg/auth/resolver.go` — resolves OpenAPI security requirements to concrete HTTP auth material
- `pkg/auth/oidc_provider.go` — OIDC token storage, auto-refresh (30s margin)
- `pkg/auth/discovery.go` — OIDC .well-known/openid-configuration endpoint discovery
- `pkg/auth/login.go` — Browser-based OIDC Authorization Code + PKCE flow
- `pkg/auth/logout.go` — Token file removal
- `pkg/auth/status.go` — Auth state display

## Key Dependencies
- `github.com/getkin/kin-openapi` — OpenAPI 3.x parsing
- `github.com/modelcontextprotocol/go-sdk` — MCP server (go-sdk v0.4.0)
- `github.com/google/jsonschema-go` — JSON Schema for tool inputs

## Build & Run
- Install latest binary: `go install github.com/rendis/mcp-openapi-proxy/cmd/mcp-openapi-proxy@latest`
- `go build -C . -o bin/mcp-openapi-proxy ./cmd/mcp-openapi-proxy`
- Config is 100% env vars: `MCP_SPEC`, optional `MCP_BASE_URL`, `MCP_TOOL_PREFIX`, `MCP_AUTH_PROFILE`, `MCP_AUTH_TOKEN`, `MCP_OIDC_ISSUER`, `MCP_OIDC_CLIENT_ID`, `MCP_OIDC_SCOPES`, `MCP_EXTRA_HEADERS`, `MCP_MAX_BODY_BYTES`, `MCP_ALLOW_INSECURE_HTTP`, `MCP_EXCLUDE_DEPRECATED`, plus `MCP_AUTH_<SCHEME>_*`
- Claude Code uses `.mcp.json`; Codex global install uses `codex mcp add <name> ... -- mcp-openapi-proxy`; Codex project-local config is manual in `./.codex/config.toml`
- Static token path: put `MCP_AUTH_TOKEN` in the MCP client config entry
- OIDC login examples:
  - `mcp-openapi-proxy login`
  - `mcp-openapi-proxy login my-api`
  - `mcp-openapi-proxy login --mcp-config ./path/to/.mcp.json`
  - `mcp-openapi-proxy login --mcp-config ./path/to/.mcp.json --server my-api`
  - `mcp-openapi-proxy login --codex-server my-api`
  - `mcp-openapi-proxy login --codex-config ~/.codex/config.toml`
  - `mcp-openapi-proxy login --codex-config ~/.codex/config.toml --server my-api`

## Conventions
- Tests: `go test ./...` — run before committing
- Registered MCP tools: `{prefix}_list_endpoints`, `{prefix}_describe_endpoint`, `{prefix}_call_endpoint`
- Endpoint IDs: `{prefix}_{method}_{sanitized_path}` (lowercase, special chars → `_`, collapsed)
- Auth resolution priority: per-scheme `MCP_AUTH_<SCHEME>_*` > global `MCP_AUTH_TOKEN` > OIDC token cache for `MCP_AUTH_PROFILE`
- `login` supports env-only mode, `login <mcp_name>` using `./.mcp.json`, `login --mcp-config <path>`, `login --mcp-config <path> --server <mcp_name>`, `login --codex-config <path>`, `login --codex-config <path> --server <name>`, and `login --codex-server <name>`
- Plain `login` is env-first, then falls back to `./.mcp.json`, then `~/.codex/config.toml` (or `$CODEX_HOME/config.toml`) when shell env is insufficient
- For config-aware login, precedence is shell env > selected config entry env (`mcpServers.<name>.env` or `mcp_servers.<name>.env`) > existing defaults
- If `login` omits the server name and the selected config contains multiple eligible entries, it lists the available `mcp-openapi-proxy` servers and prompts you to choose one on interactive stdin
- `.mcp.json` and Codex TOML login discovery only consider direct `command` values whose normalized basename is `mcp-openapi-proxy` (including full paths and `.exe`); wrappers like `go`, `env`, `docker`, or shell scripts are intentionally ignored
- Codex global install is documented via `codex mcp add <name> ... -- mcp-openapi-proxy`; Codex project-local config is manual in `./.codex/config.toml`
- For this stdio server, use `mcp-openapi-proxy login` for API auth; `codex mcp login` is not the correct flow
- Tokens stored at `~/.mcp-openapi-proxy/{profile}-tokens.json` with 0600 perms
- `list_endpoints` returns lightweight discovery items with `toolName`, `method`, `path`, `description`, `requiredAuth`, `tags`, `deprecated`
- `describe_endpoint` returns the full normalized OpenAPI contract for one endpoint
- `call_endpoint` input uses `toolName` plus `path`, `query`, `headers`, `cookies`, `body`
- `call_endpoint` output is always an envelope: `{status, content_type, headers, body}` and marks API `4xx/5xx` as `IsError=true`
- Deprecated endpoints are registered by default and skipped only when `MCP_EXCLUDE_DEPRECATED=1`
- `client.Do()` returns `*client.Response` with StatusCode, Headers, ContentType, RawContentType, Body
- stdio transport only

## Application Upgrades and API Catalog Compatibility

- Before updating this MCP or **any application connected to Container APIs MCP**, read `docs/container-apis.md`, section "API upgrade resilience". Do not rely on this chat's memory, an old snapshot, or hardcoded endpoint counts.
- Preserve the two-tool contract: `container_api_discover`, `container_api_call`. No hardcoded endpoint allowlists or silently excluded new APIs. Keep full pagination, operation descriptions, and existing per-app auth behavior.
- Runtime uses **static, version-controlled OpenAPI snapshots**, with no implicit fetches or TTL refresh. After upgrading an application, deliberately inspect the new official API spec and compare method/path/operation, parameters, body, response and auth; update and commit the static snapshot only after validation. `refresh=true` is a manual in-memory reload, not a persisted spec update. If no live spec is published, label completeness **unverified** and test newly documented endpoints via generic `method` + `request_path` when available.
- Verify representative non-destructive read calls and the two MCP tool schemas. A successful HTTP health check, service restart, or unchanged endpoint count alone does **not** pass API compatibility verification.
- Keep API compatibility checks and app-version-to-schema provenance in the upgrade acceptance evidence; if unavailable, explicitly report what was not verified. Do not enable competing automatic updaters or disable the generic raw-path fallback just because one app's published spec lags its version. See `docs/container-apis.md` for the current updater decision status and security gate.
- For cross-repository application upgrades, this AGENTS.md is **not automatically loaded**. The coordinating upgrade agent must explicitly include these requirements in its task instructions or read the common upgrade entrypoint before work begins.

## Gotchas
- `go-sdk` API may change — check import paths if build fails
- `jsonschema-go` uses `json.RawMessage` for Default field
- kin-openapi `SchemaRef.Value.Type` returns `*openapi3.Types` (slice), not a string — use `.Slice()`
- Version hardcoded as `0.1.0` in `server.go`
- `swag init` generates Swagger 2.0 output; convert `swagger.json` with `swagger2openapi` before `LoadSpec` / `MCP_SPEC` because this repo only supports OpenAPI 3.x at runtime
- Authenticated requests to non-loopback `http://` URLs are blocked unless `MCP_ALLOW_INSECURE_HTTP=1`
- The registered MCP tools intentionally omit `OutputSchema` to keep `tools/list` small; detailed endpoint contracts come from `describe_endpoint`
- `multipart/form-data`, `application/x-www-form-urlencoded`, text bodies, and `application/octet-stream` are supported
- Path/query/header/cookie serialization follows OpenAPI `style` / `explode`; path params are URL-encoded
- Non-JSON API responses are returned as raw text strings; binary responses are wrapped as base64 objects
- Trailing slash on `MCP_BASE_URL` is stripped automatically
- `.mcp.json` / Codex config lookup and interactive server selection are implemented only for `login`; `serve`, `logout`, and `status` still read process env only
- OIDC token refresh uses detached context (context.Background)
- Token file writes are atomic (tmp + rename)
