# Container APIs MCP — operational contract and API upgrades

This is the independently managed OpenAPI/REST API MCP on OC. It does not
start, require, or supervise a Docker MCP process. The existing
`tunnel-client-container-apis.service` is the only service owner.

## Tool contract

- `container_api_discover`: browse per-application OpenAPI endpoints,
  pagination, schema/source/freshness; `refresh=true` triggers explicit refresh.
- `container_api_call`: call a discovered operation with the complete
  arguments, or invoke an undocumented endpoint by `method` and
  `request_path`, anchored to the configured application's base URL.
- Credentials remain on the OC server, in the current referenced environment
  files; do not put tokens in prompts, MCP tool arguments or this repository.
- Do not expose Docker Engine management, shell, or host access through this
  MCP. Docker receives its own independently selected MCP upstream.

## Optional provider-scoped tool groups (HNC)

An MCP instance may opt into `tool_groups` in its `MCP_APPS_CONFIG`. A group
maps one app to allowed URL prefixes and exact paths, and registers
`<group>_list` / `<group>_execute`. Group execute rejects requests and
indexed operations outside that group's declared path scope. Without
`tool_groups` the existing two-tool contract remains unchanged.

For the Homelab Network Control instance only, `agh_list(native=true)`,
`tplink_list(native=true)`, and `lucky_list(native=true)` call the existing
authenticated `/v1/native-endpoints` metadata API and show source-discovered
paths, source version, and whether a reviewed facade mapping exists. Native
catalog entries without a facade mapping remain **discovery-only**; listing one
does not add an arbitrary native write path. The `tailscale_list` OpenAPI
already covers the complete separately published Tailscale central API.
This optional mode does not alter the Container APIs MCP runtime.

HNC sets `native_by_default: true` on its TP-Link group. `tplink_list()`
pages the source catalog. `tplink_list(native=false)` pages the indexed
facade, and `tplink_list(operation=...)` still describes one facade operation.
Catalog metadata includes reviewed facade mappings and the subset currently
indexed in the loaded OpenAPI snapshot. The execute tool uses the existing
scope and authentication.

## API upgrade resilience — static by default

**Use a version-controlled static API catalog at runtime. No background refresh
and no implicit live-fetch during discovery or calls.** Application upgrades
must be followed by an API compatibility audit, then deliberate snapshot
promotion and an explicit MCP restart for the final persisted catalog.

1. Use configured local OpenAPI/Swagger snapshots when the MCP starts.
   `container_api_discover` and `container_api_call` never fetch upstream
   specifications during normal operation, even if `live_spec_url` is set.
2. During an authorized application upgrade only, capture application version,
   image reference and digest, current OpenAPI snapshot, and the deployment
   configuration. Keep an inert rollback copy and review release notes first.
3. After upgrading, collect the new OpenAPI/Swagger document from a verified
   first-party URL/source **when available**; compare method, path, operation,
   parameters, request bodies, response shapes, authentication, deprecations
   and removals. Do not infer that equal endpoint counts means compatibility.
4. Explicit `container_api_discover(app=..., refresh=true)` reloads a configured
   live spec (or local spec) into **current MCP memory** for a deliberate
   post-upgrade check. This is not a Git snapshot and does not survive restart.
   Validate the candidate before promoting it to the maintained static file.
5. After validation, replace the static snapshot in its authoritative
   local-only Git directory at
   `/root/.config/mcp-openapi-proxy/container-apis/specs/`. Commit only
   the verified snapshot and an application-version compatibility note to the
   **local** `/root/.config/mcp-openapi-proxy/container-apis/.git`; no remote
   is configured, and `apps.json`/backups/credentials are excluded. Restart
   the single Container APIs MCP owner once using
   stop -> replace -> start -> verify. Never launch parallel MCP processes
   as a test.
6. On fetch or schema failure, keep the last-known-good catalog and explicitly
   mark the upgrade's API coverage as **unverified**. Preserve service-side
   credentials and continue permitting known safe endpoints. For a documented
   but not yet indexed new endpoint, `method`+`request_path` can be used
   under the configured app base URL; it cannot discover unseen endpoints.
7. If the application has no usable official spec, inspect first-party API
   documentation or source at upgrade time. Maintain a versioned local
   snapshot and do not claim to enumerate undocumented endpoints.

As checked in ChatGPT on 2026-11-10, 11 apps are configured:
`alist`, `bazarr`, `emby`, `jellyfin`, `jellyseerr`, `prowlarr`,
`qbittorrent`, `radarr`, `sonarr`, `stash`, `whisparr`.
`bazarr` has a verified official live Swagger source at `/api/swagger.json`
for **manual post-upgrade audit only**. The other ten use static snapshots,
which may not be complete after a new app version.

## Unified container-upgrade policy (decision status)

The desired design is **one authoritative updater**, one documented
preflight / postflight audit, and no overlapping container auto-updaters.

- The legacy `containrrr/watchtower` upstream was archived in December 2025
  and is not selected for new production use.
- Installed DKR Dozzle is `v10.7.3`, with actions disabled and a
  socket mount marked `:ro` (which does **not** restrict the Docker Engine
  API to reads); latest Dozzle 11.x supports on-demand and scheduled
  image updates, but would require enabling container mutation authority.
  Dozzle's separate MCP interface is **read-only** and cannot execute full
  Docker CLI. No Dozzle upgrade or permissions change is authorized by this
  document.
- Existing Dockge manages the Compose source-of-truth at `/opt/stacks`.
  Continue using the existing managed Compose workflow for intentional
  upgrades **until** one updater is approved and verified. No competing
  Watchtower/Dozzle scheduled updates. Some standalone containers are not
  Dockge-managed; track exceptions rather than silently replacing their
  deployment mechanism.
- Dozzle's image startup/health rollback does **not** validate application API
  compatibility or reverse database migrations. The post-upgrade API check
  above is required regardless of update tool.
- Before enabling Dozzle Actions / scheduled updates: assess the current
  browser/UI exposure, authentication, Docker socket authority, target image
  tags and Compose configuration ownership. Obtain explicit approval for
  any change to that security boundary; do not enable auto-update while the
  API audit step can be bypassed.
- An application's update is **not complete** until image/version,
  health checks, representative API calls, OpenAPI diff and rollback state
  have been recorded. A container merely reaching 'running' is insufficient.

Official primary references (verified 2026-11-10):
`https://github.com/containrrr/watchtower`,
`https://dozzle.dev/guide/updates`,
`https://dozzle.dev/guide/mcp`, and
`https://github.com/louislam/dockge`.

## Split cutover and rollback

On 2026-11-10, the `40-unified-docker-mcp.conf` systemd drop-in was moved
to the inert `40-unified-docker-mcp.conf.disabled-20261110` file in the
same drop-in directory. The original
`tunnel-client-container-apis.service` was stopped, reloaded and started
once, with no parallel service. It now starts only the two-tool OpenAPI MCP;
`tunnel-client-docker-mcp-dkr.service` remains stopped and disabled.

To roll back **this service switch only**, stop the Container APIs owner,
restore the archived drop-in as a `.conf` file, reload systemd and start the
owner once, then verify the expected tools and backend children. Do not
re-enable the legacy Docker Tunnel at the same time. No credential or network
exposure changes are part of this split.

Previous unified architecture, tests and cutover notes are retained as a
historical record in `docs/archive/unified-container-docker-mcp-20261109.md`.
