package setup

// DefaultConfig is the wayfindr.toml Init writes when there is none. It sets
// only what design §4 defaults anyway, so it parses to the same Config as an
// empty file; storage.dsn is left out so it follows the data directory.
const DefaultConfig = `# Wayfindr configuration. Reference: docs/design.md §4.
# The daemon reloads this file on change. Unknown keys are errors.

[server]
listen = "127.0.0.1:7777"   # loopback only

[storage]
driver = "sqlite"           # dsn defaults to <data>/wayfindr.db

[index]
refresh_interval = "1h"     # how often HTTP connectors are re-polled

# Optional: an OpenAI-compatible embeddings endpoint for semantic search.
# Without it, search is fuzzy-only.
#
# [embedding]
# base_url   = "http://127.0.0.1:11434/v1"
# model      = "nomic-embed-text"
# dimensions = 768

# Add one table per connector, then run ` + "`wayfindr auth <name>`" + ` for OAuth:
#
# [connectors.linear]
# url = "https://mcp.linear.app/mcp"
#
# [connectors.filesystem]
# command = "npx"
# args    = ["-y", "@modelcontextprotocol/server-filesystem", "/path/to/dir"]
`
