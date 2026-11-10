> Historical record only (2026-11-09 unified runtime). Superseded by docs/container-apis.md and the 2026-11-10 split; DO NOT use as a current deployment runbook.

# Unified Container APIs + Docker MCP

This repository is the single source-management repository for the HTTP/OpenAPI
container backend and the pinned upstream Docker MCP implementation under
`third_party/docker-mcp` (versioned upstream source snapshot, not a separately configured production app).
The original project of the Docker backend is `L337-org/docker-mcp` (MIT).

## ChatGPT tools

When `MCP_APPS_CONFIG` is set and `MCP_DOCKER_COMMAND` is unset, retain the
existing **two-tool** Container APIs interface with no behavior changes.

When `MCP_DOCKER_COMMAND` is set to an absolute executable path, the same
MCP stdio server exposes exactly **four** tools:

- `container_api_discover` — browse all indexed application OpenAPI endpoints.
- `container_api_call` — invoke any indexed application endpoint.
- `docker_api_discover` — browse ALL tools advertised by the original Docker MCP;
  filter, page, or request a tool's original complete JSON Schema.
- `docker_api_call` — forward an operation and its original arguments, and
  return the original MCP content/error state. No Docker command allowlist is
  introduced by this bridge.

Docker SDK, Docker CLI, `compose`, and extended upstream functionality remain
implemented and validated by the pinned original Docker MCP process. The Go
bridge launches it as one private stdio child of the single parent MCP runtime;
there is no second Tunnel identity or parallel instance. Operations remain
subject to the target Docker daemon's capabilities and normal per-action approval.

## Runtime configuration (values and credentials are NOT stored in this repo)

- `MCP_APPS_CONFIG`: existing application OpenAPI catalog.
- `MCP_DOCKER_COMMAND`: absolute executable under
  `third_party/docker-mcp/.venv/bin/docker-mcp-server`.
- `DOCKER_MCP_SERVER_HOSTS`: reuse the current Docker MCP endpoint configuration;
  never substitute a different host or broaden its network exposure.
- Existing application authentication continues to use server-side env refs.

## No-parallel cutover and rollback

1. Verify this source tree is clean, tests pass, and the pinned Docker subtree
   has installed dependencies in its private venv; inspect currently running
   Tunnel owners, process identities and existing configuration without
   printing credentials. Save inert rollback copies of the former binary/config.
2. Stop the old `docker-mcp-dkr` Tunnel Runtime using its single supervisor,
   confirm the old Docker MCP process and Tunnel identity have stopped.
3. Stop the `container-apis` Tunnel client; build/install the Go binary **in
   place**, set `MCP_DOCKER_COMMAND` and existing `DOCKER_MCP_SERVER_HOSTS` in
   the original owner's service environment, and start `container-apis` once.
4. Verify exactly four schemas, enumerate the complete Docker operations
   (including all former tools), call `docker_api_call(system_ping)` and a
   representative Container endpoint, and check only one Tunnel/session owner.
5. If readiness or tools fail, stop the replacement first, restore its inert
   configuration/binary backup, start the original Container API owner, then
   restore the original Docker MCP owner. Verify each runtime after rollback.

Do not launch a shadow MCP server, alternate port, duplicate Tunnel connection,
or other parallel production instance to test a cutover. Offline Go unit tests
using an in-memory stub do not launch any Docker subprocess or tunnel.

## Upstream update

Docker MCP is vendored as a complete tracked source snapshot at
`third_party/docker-mcp` with a pinned upstream commit noted in its
`UPSTREAM_PIN.md`. The current upstream checkout has shallow Git history,
so `git subtree` import is not used. To update: obtain and verify a new
upstream revision, inspect its tracked-file diff (including deleted files),
refresh the snapshot with `git archive`, update the pin, and run both upstream
and Go tests. Keep bridge changes out of the upstream directory.

## Verified local deployment — 2026-11-09 13:33 Asia/Taipei

- Git repository: this monorepo, local HEAD contains the Go bridge and complete
  Docker MCP source snapshot. Both original Git checkouts were left intact.
- Tests: Go `go test ./...` and `go vet ./...` passed; upstream Docker MCP
  `pytest -m 'not integration'`: **1390 passed, 1 skipped, 94 deselected**.
- Old Docker MCP systemd owner: stopped and disabled to prevent it returning
  on the next boot. Original Docker process and Tunnel are not running.
- New owner: `tunnel-client-container-apis.service` active and enabled, with
  one Go MCP child and one pinned Docker Python MCP child (no second Tunnel).
- Dedicated Go binary: `bin/mcp-openapi-proxy`, preserving the system-wide
  `/usr/local/bin/mcp-openapi-proxy` used by unrelated clients.
- Startup: **4 tools / 10 apps / 1600 indexed OpenAPI endpoints / 165 Docker
  operations**; `/healthz` and `/readyz` returned HTTP 200.
- Existing `container_api_discover` succeeded after cutover. Current ChatGPT
  tool snapshot has not refreshed to include the new `docker_api_*` tools;
  user-facing Docker invocation is **not yet verified**, even though the new
  backend registered its full catalog. Do not claim full client acceptance.
- All service profile changes are backed by an inert pre-cutover copy at
  `/root/.config/tunnel-client/container-apis.yaml.pre-unified-20261109`.
- The old Docker app registration remains in ChatGPT but its old Runtime is
  inactive; a client-side schema/connection refresh may be required.
- No changes were made to any DKR container, image, media files, or Emby config.

## API upgrade resilience (2026-11-09)

The Container APIs backend keeps its same two MCP tools, without a fixed
allowlist of application operations. For every registered application:

- `container_api_discover(app=...)` enumerates the complete currently indexed
  OpenAPI catalog (paginated at up to 200 operations per response), with
  `source` and `refreshError` explicitly reporting freshness and failures.
- A configured `live_spec_url` is fetched on demand at a 10-minute default
  TTL. `refresh=true` forces a new fetch; an unsuccessful refresh preserves
  the last known working catalog. Local spec files are also reloaded after
  TTL or explicitly with `refresh=true`.
- `container_api_call(app=..., operation=...)` keeps typed calls as before.
  New or undocumented endpoints can use `method` + `request_path` instead of
  operation name, with `path`, `query`, `headers`, `cookies`, `content_type`,
  and `body`. The existing application's auth references are reused; no
  method or endpoint allowlist is introduced. The target remains anchored to
  the configured app base URL so credentials cannot be redirected to another
  host by passing a full URL.
- A local static snapshot does **not** prove completeness after an application
  upgrade. When the upstream does not publish an accessible OpenAPI document,
  the catalog remains explicitly labeled `local_snapshot`; the generic
  request mode still permits new API paths. No system can enumerate endpoints
  that a service does not expose through documentation or introspection.

`bazarr` is configured with its verified live Swagger 2 document at
`/api/swagger.json` (automatically converted by the existing parser). The
other nine apps retain their stored specs until a real live source is verified.
The parser explicitly bypasses kin-openapi's process-global URI file cache so
updates to local spec files are actually visible to the long-running daemon.

Tests cover live schema changes, local file changes, full query/body/auth
forwarding for new endpoints, and failure fallback without a catalog wipe.
