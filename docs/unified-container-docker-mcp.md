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
