package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/atomicpages/wayfindr/internal/store"
)

// callArgs are call_tool's arguments.
type callArgs struct {
	Name      any             `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// callTool validates the call and forwards it (design §7.6): split the
// qualified name, look the tool up in the catalog, validate the arguments
// against its inputSchema, then call the upstream and return its result
// unchanged, isError results included.
func (g *Gateway) callTool(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	var a callArgs
	if len(req.Params.Arguments) > 0 {
		// A malformed object leaves name unset, which is reported below.
		_ = json.Unmarshal(req.Params.Arguments, &a)
	}
	name, _ := a.Name.(string)
	if strings.TrimSpace(name) == "" {
		return g.errorResult(&Error{Kind: KindInvalidName, Case: CaseMissingName}), nil
	}
	// Connector names may not contain dots, so the first one splits the
	// qualified name unambiguously.
	connector, tool, ok := strings.Cut(name, ".")
	if !ok || connector == "" || tool == "" {
		return g.errorResult(&Error{Kind: KindInvalidName, Case: CaseUnqualified, Tool: name}), nil
	}

	t, err := g.catalog.GetTool(ctx, g.userID, connector, tool)
	if errors.Is(err, store.ErrNotFound) {
		return g.errorResult(g.unknownTool(name, connector)), nil
	}
	if err != nil {
		return g.errorResult(&Error{Kind: KindInternal, Case: CaseCatalog, Tool: name, Connector: connector, Err: err}), nil
	}

	args := a.Arguments
	if isNull(args) {
		args = nil
	}
	if err := g.validate(t, name, args); err != nil {
		return g.errorResult(err), nil
	}

	res, err := g.upstreams.Call(ctx, connector, tool, args)
	if err != nil {
		return g.errorResult(err), nil
	}
	return res, nil
}

// unknownTool is the error for a name the catalog doesn't have, telling an
// unconfigured connector apart from a missing tool.
func (g *Gateway) unknownTool(name, connector string) error {
	for _, s := range g.upstreams.Status() {
		if s.Connector == connector {
			return &Error{Kind: KindUnknownTool, Case: CaseNotInCatalog, Tool: name, Connector: connector}
		}
	}
	return &Error{Kind: KindUnknownTool, Case: CaseNoConnector, Tool: name, Connector: connector}
}

// validate checks args, a JSON object or nil (meaning {}), against t's
// inputSchema. A schema that does not compile is logged once and skipped:
// the upstream then judges the arguments itself.
func (g *Gateway) validate(t store.Tool, name string, args json.RawMessage) error {
	if args != nil && !isObject(args) {
		return &Error{Kind: KindInvalidArguments, Case: CaseNotObject, Tool: name, Connector: t.Connector}
	}
	e, fresh := g.schemas.get(t.Definition)
	if e.err != nil {
		if fresh {
			g.log.Warn().Err(e.err).Str("connector", t.Connector).Str("tool", t.Name).
				Msg("input schema does not compile; forwarding calls without validation")
		}
		return nil
	}
	if e.schema == nil {
		return nil
	}
	if args == nil {
		args = json.RawMessage("{}")
	}
	detail, err := e.schema.check(args)
	if err != nil {
		return &Error{Kind: KindInvalidArguments, Case: CaseNotObject, Tool: name, Connector: t.Connector, Err: err}
	}
	if detail != "" {
		return &Error{Kind: KindInvalidArguments, Case: CaseSchemaMismatch, Tool: name, Connector: t.Connector, Detail: detail}
	}
	return nil
}

func isNull(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	return len(t) == 0 || slices.Equal(t, []byte("null"))
}

func isObject(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	return len(t) > 0 && t[0] == '{'
}
