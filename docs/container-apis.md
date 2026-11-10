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

## API upgrade resilience

**Prefer live OpenAPI where a working first-party specification is available,
with static snapshot fallback.** A dynamic catalog is not the same as
generating undocumented endpoints automatically.

1. At start, index the configured local OpenAPI/Swagger snapshot.
2. If a verified `live_spec_url` exists, refresh its catalog on discovery
   using the configured TTL (default 600 s), or explicitly with
   `container_api_discover(app=..., refresh=true)`. Do not fetch on every call.
3. Swap the active catalog only after a complete, valid spec loads. On failure,
   retain the last-known-good catalog. Distinguish `live_openapi`,
   `local_snapshot`, and `local_snapshot_fallback` in responses.
4. After upgrading an application, explicitly refresh and compare
   **method + path + operation** identity sets, not only endpoint totals.
   Verify representative read-only calls and authentication.
5. If no trustworthy live spec exists, keep a versioned local snapshot, mark
   completeness **unverified after an upgrade**, and use verified
   `method`+`request_path` calls for newly documented endpoints. Refresh
   the saved snapshot from first-party docs/source when available; do not
   hallucinate API endpoints or silently overwrite the baseline.
6. For a raw endpoint call, the method and path are anchored to the app's
   configured base URL and use its existing server-side auth references.
   Respect the ordinary approval boundary for writes and destructive calls.

As verified on 2026-11-10 in ChatGPT, 11 apps are indexed:
`alist`, `bazarr`, `emby`, `jellyfin`, `jellyseerr`, `prowlarr`,
`qbittorrent`, `radarr`, `sonarr`, `stash`, `whisparr`.
Only `bazarr` currently has a verified live Swagger source
(`/api/swagger.json`); the other ten use local snapshots. A forced Bazarr
refresh returned `source=live_openapi` and no refresh error.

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
