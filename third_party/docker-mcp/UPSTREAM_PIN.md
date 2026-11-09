# Docker MCP vendored upstream pin

Source: https://github.com/L337-org/docker-mcp
Revision: `b45e5b328e656e53d9d3646bc936275aadbe64ea`
License: MIT (`LICENSE`)

This directory is a tracked source snapshot to keep both MCP backends in one
Git repository. The upstream checkout was shallow and did not support a normal
Git subtree import. No local runtime environment, credentials, or `.git`
metadata are included. Keep integration glue in `pkg/server`.
