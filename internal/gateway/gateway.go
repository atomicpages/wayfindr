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

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"

	"github.com/atomicpages/wayfindr/internal/store"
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
	// AuthURL returns the daemon URL that starts a connector's auth flow
	// (/auth/<connector>). It supplies the link for needs_auth connectors
	// and errors that carry none. Optional.
	AuthURL func(connector string) string
}

// Gateway is the client-facing MCP endpoint. It is an http.Handler for
// POST, GET, and DELETE /mcp.
type Gateway struct {
	upstreams Upstreams
	catalog   Catalog
	userID    string
	log       zerolog.Logger
	authURL   func(connector string) string
	schemas   *schemaCache
	handler   http.Handler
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
		authURL:   opts.AuthURL,
		schemas:   newSchemaCache(),
	}
	server := mcp.NewServer(
		&mcp.Implementation{Name: "wayfindr", Version: version},
		// A stateless handler can push neither list_changed nor log
		// messages, so declare tools without listChanged and no logging;
		// the SDK would advertise both by default (design §7.7).
		&mcp.ServerOptions{Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}}},
	)
	server.AddTool(searchToolsTool(), g.searchTools)
	server.AddTool(callToolTool(), g.callTool)
	g.handler = mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true},
	)
	return g
}

// ServeHTTP serves the MCP endpoint.
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.handler.ServeHTTP(w, r)
}
