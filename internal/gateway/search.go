package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/atomicpages/wayfindr/internal/store"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// searchResponse is search_tools' result, in the shape prd.md specifies.
type searchResponse struct {
	Tools       []json.RawMessage `json:"tools"`
	Page        int               `json:"page"`
	Size        int               `json:"size"`
	HasMore     bool              `json:"has_more"`
	Unavailable []unavailable     `json:"unavailable"`
}

// unavailable is one connector that is not ready: prd.md's
// {connector, status}, plus the advice that says what to do about it.
type unavailable struct {
	Connector string `json:"connector"`
	Status    string `json:"status"`
	Summary   string `json:"summary,omitempty"`
	Action    string `json:"action,omitempty"`
	Link      string `json:"link,omitempty"`
}

// searchArgs are search_tools' arguments. Numbers decode as float64 so that
// a client sending 5.0 for an integer is not refused for it.
type searchArgs struct {
	Query      *string   `json:"query"`
	Page       *float64  `json:"page"`
	Size       *float64  `json:"size"`
	Connectors *[]string `json:"connectors"`
}

// searchQuery is a validated search_tools request.
type searchQuery struct {
	text       string
	page, size int
	connectors []string
}

func (g *Gateway) searchTools(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	statuses := g.upstreams.Status()
	q, err := parseSearch(req.Params.Arguments, statuses)
	if err != nil {
		return g.errorResult(err), nil
	}
	vec, modelID := g.queries.embed(ctx, q.text)
	page, err := g.catalog.Search(ctx, store.SearchQuery{
		UserID:     g.userID,
		Text:       q.text,
		Vector:     vec,
		ModelID:    modelID,
		Connectors: q.connectors,
		Page:       q.page,
		Size:       q.size,
	})
	if err != nil {
		return g.errorResult(&Error{Kind: KindInternal, Case: CaseCatalog, Err: err}), nil
	}
	resp := searchResponse{
		Tools:       make([]json.RawMessage, 0, len(page.Tools)),
		Page:        q.page,
		Size:        q.size,
		HasMore:     page.HasMore,
		Unavailable: g.unavailable(statuses, q.connectors),
	}
	for _, t := range page.Tools {
		def, err := qualify(t)
		if err != nil {
			return g.errorResult(&Error{Kind: KindInternal, Case: CaseCatalog, Err: err}), nil
		}
		resp.Tools = append(resp.Tools, def)
	}
	b, err := json.Marshal(resp)
	if err != nil {
		return g.errorResult(&Error{Kind: KindInternal, Case: CaseCatalog, Err: err}), nil
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, nil
}

// parseSearch validates search_tools' arguments against the configured
// connectors in statuses: size 1 to 10 (default 5), page at least 1
// (default 1), a non-blank query, and only configured connectors.
func parseSearch(raw json.RawMessage, statuses []upstream.ConnectorStatus) (searchQuery, error) {
	var a searchArgs
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &a); err != nil {
			return searchQuery{}, &Error{Kind: KindInvalidSearch, Case: CaseMalformedSearch, Err: err}
		}
	}
	q := searchQuery{page: 1, size: defaultSize}
	if a.Query == nil || strings.TrimSpace(*a.Query) == "" {
		return q, &Error{Kind: KindInvalidSearch, Case: CaseMissingQuery}
	}
	q.text = *a.Query
	if a.Page != nil {
		p, ok := wholeNumber(*a.Page)
		if !ok || p < 1 {
			return q, &Error{Kind: KindInvalidSearch, Case: CaseBadPage, Detail: fmt.Sprint(*a.Page)}
		}
		q.page = p
	}
	if a.Size != nil {
		s, ok := wholeNumber(*a.Size)
		if !ok || s < 1 || s > maxSize {
			return q, &Error{Kind: KindInvalidSearch, Case: CaseBadSize, Detail: fmt.Sprint(*a.Size)}
		}
		q.size = s
	}
	if a.Connectors != nil {
		configured := make([]string, 0, len(statuses))
		for _, s := range statuses {
			configured = append(configured, s.Connector)
		}
		for _, c := range *a.Connectors {
			if !slices.Contains(configured, c) {
				return q, &Error{Kind: KindInvalidSearch, Case: CaseUnknownConnector, Connector: c, Configured: configured}
			}
		}
		q.connectors = *a.Connectors
	}
	return q, nil
}

// wholeNumber returns f as an int if it is a whole number in a sane range.
func wholeNumber(f float64) (int, bool) {
	if f != math.Trunc(f) || math.Abs(f) > 1e9 {
		return 0, false
	}
	return int(f), true
}

// qualify returns t's definition with its name rewritten to the qualified
// name <connector>.<tool> (GLOSSARY: Tool). Every other field is passed
// through as the upstream sent it, annotations included, so client
// permission prompts keep working (ADR 0001).
func qualify(t store.Tool) (json.RawMessage, error) {
	var def map[string]json.RawMessage
	if err := json.Unmarshal(t.Definition, &def); err != nil {
		return nil, fmt.Errorf("decode definition of %s.%s: %w", t.Connector, t.Name, err)
	}
	name, err := json.Marshal(t.Connector + "." + t.Name)
	if err != nil {
		return nil, err
	}
	def["name"] = name
	return json.Marshal(def)
}

// unavailable lists the connectors that are not ready, with advice derived
// from the error that put each in its state. A non-empty filter limits it
// to the connectors searched.
func (g *Gateway) unavailable(statuses []upstream.ConnectorStatus, filter []string) []unavailable {
	out := []unavailable{}
	for _, s := range statuses {
		if s.State == upstream.StateReady || (len(filter) > 0 && !slices.Contains(filter, s.Connector)) {
			continue
		}
		a := g.statusAdvice(s)
		out = append(out, unavailable{
			Connector: s.Connector,
			Status:    string(s.State),
			Summary:   a.Summary,
			Action:    a.Action,
			Link:      a.Link,
		})
	}
	return out
}

// statusAdvice says what a connector's state means and how to fix it: the
// advice upstream gives for the error that put it there, or, for a state
// entered without one, the glossary's reading of the state.
func (g *Gateway) statusAdvice(s upstream.ConnectorStatus) Advice {
	var a Advice
	if s.Kind != "" {
		a = Advice(upstream.Advise(&upstream.Error{Connector: s.Connector, Kind: s.Kind, Case: s.Case, Ref: s.Ref}))
	}
	if a.Summary == "" {
		a.Summary, a.Action = stateAdvice(s)
	}
	if s.State == upstream.StateNeedsAuth && a.Link == "" {
		a.Link = g.link(s.Connector)
	}
	return a
}

// stateAdvice is the advice a state gives on its own (GLOSSARY: Connector
// states).
func stateAdvice(s upstream.ConnectorStatus) (summary, action string) {
	switch s.State {
	case upstream.StateStarting:
		return "The connector is still connecting.", "Try again in a moment."
	case upstream.StateNeedsAuth:
		return "The connector needs to be authorized.", "Open the link to authorize it."
	case upstream.StateAuthError:
		return "The connector's auth cannot work as configured: " + s.Reason, "Fix the connector's config; `wayfindr status` has the details."
	case upstream.StateUnreachable:
		return "The upstream cannot be reached: " + s.Reason, "Wayfindr reconnects on the next call."
	case upstream.StateReady:
		return "", ""
	}
	return s.Reason, "Run `wayfindr status` for details."
}

// link is the URL that starts connector's auth flow, or "" if none is
// configured.
func (g *Gateway) link(connector string) string {
	if g.authURL == nil {
		return ""
	}
	return g.authURL(connector)
}
