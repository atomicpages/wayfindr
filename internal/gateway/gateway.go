// Package gateway is the client-facing MCP server: one stateless Streamable
// HTTP handler exposing exactly two meta-tools, search_tools and call_tool
// (ADR 0001, docs/design.md §7.6). Searches run against the catalog; calls
// are validated against the cached inputSchema and forwarded to the
// upstream. Every gateway-side failure reaches the client as an isError
// result that names the fix.
//
// gateway sits below daemon, which wires its handler into httpd's
// Handlers.MCP.
package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/toolsonly"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// Upstreams calls connectors' tools and reports their states.
// *upstream.Manager satisfies it.
type Upstreams interface {
	// Call fails only with an *upstream.Error.
	Call(ctx context.Context, connector, tool string, args json.RawMessage) (*mcp.CallToolResult, error)
	Status() []upstream.ConnectorStatus
}

// Catalog reads the catalog. store.Store satisfies it.
type Catalog interface {
	GetTool(ctx context.Context, userID, connector, name string) (store.Tool, error)
	Search(ctx context.Context, q store.SearchQuery) (store.SearchPage, error)
}

// Options configures a Gateway.
type Options struct {
	Upstreams Upstreams
	Catalog   Catalog
	// UserID owns the catalog rows searched. Local mode has one user.
	UserID string
	Logger zerolog.Logger
	// Version is the Wayfindr version sent to clients as serverInfo. Empty
	// means "dev".
	Version string
	// Embedder embeds search queries for hybrid search. Nil means no
	// embedding provider is configured: search is lexical only.
	Embedder Embedder
	// EmbedTimeout bounds one query embedding (embedding.timeout). Zero
	// means config.DefaultEmbeddingTimeout.
	EmbedTimeout time.Duration
}

// Gateway is the client-facing MCP endpoint. It is an http.Handler for
// POST, GET, and DELETE /mcp.
type Gateway struct {
	upstreams Upstreams
	catalog   Catalog
	userID    string
	log       zerolog.Logger
	schemas   *schemaCache
	queries   *queryEmbedder
	handler   http.Handler
}

// SetEmbedder replaces the query embedder and its timeout, as on an
// EmbeddingChanged config reload. A nil e (an untyped nil interface)
// removes it, so search becomes lexical only. Cached query vectors are
// keyed by model identity, so none is reused under another model.
func (g *Gateway) SetEmbedder(e Embedder, timeout time.Duration) {
	g.queries.set(e, timeout)
}

// New returns a Gateway serving one mcp.Server with search_tools and
// call_tool over a stateless Streamable HTTP handler, which serves every
// supported client protocol version (design §7.6, spike R1).
func New(opts Options) *Gateway {
	version := opts.Version
	if version == "" {
		version = "dev"
	}
	g := &Gateway{
		upstreams: opts.Upstreams,
		catalog:   opts.Catalog,
		userID:    opts.UserID,
		log:       opts.Logger,
		schemas:   newSchemaCache(),
		queries:   newQueryEmbedder(opts.Embedder, opts.EmbedTimeout, opts.Logger),
	}
	server := mcp.NewServer(
		&mcp.Implementation{Name: "wayfindr", Version: version},
		// A stateless handler can push neither list_changed nor log
		// messages, so declare tools without listChanged and no logging;
		// the SDK would advertise both by default (design §7.7).
		&mcp.ServerOptions{Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}}},
	)
	// prompts/*, resources/*, and completion/* are -32601, as from a server
	// that never implemented them, not the SDK's empty lists (design §7.6).
	server.AddReceivingMiddleware(toolsonly.Middleware)
	server.AddTool(searchToolsTool(), g.searchTools)
	server.AddTool(callToolTool(), g.callTool)
	g.handler = mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true, MaxRequestBodyBytes: maxRequestBody},
	)
	return g
}

// maxRequestBody bounds the body of a request to /mcp; a larger one is 413
// "request body exceeds 4194304 bytes". The largest legitimate body is a
// call_tool whose arguments carry a document or a file for the upstream,
// so the cap is generous, but it bounds what one request can make the
// daemon buffer (design §7.6). It equals the SDK's default today and is set
// explicitly so an SDK upgrade can't change it unnoticed.
const maxRequestBody = 4 << 20

// ServeHTTP serves the MCP endpoint.
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.handler.ServeHTTP(w, r)
}
