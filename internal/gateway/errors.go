package gateway

import (
	"errors"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/atomicpages/wayfindr/internal/redact"
	"github.com/atomicpages/wayfindr/internal/upstream"
)

// Kind is the coarse class of a gateway-side failure (GLOSSARY: Kind). It
// is a closed set.
type Kind string

// Kinds.
const (
	// KindInvalidSearch: search_tools' arguments are out of range or
	// malformed.
	KindInvalidSearch Kind = "invalid_search"
	// KindInvalidName: call_tool's name is missing or not a qualified name.
	KindInvalidName Kind = "invalid_name"
	// KindUnknownTool: the catalog has no tool by the qualified name.
	KindUnknownTool Kind = "unknown_tool"
	// KindInvalidArguments: call_tool's arguments do not match the tool's
	// inputSchema. The upstream was not called.
	KindInvalidArguments Kind = "invalid_arguments"
	// KindInternal: Wayfindr itself failed (the catalog could not be read,
	// or upstream failed outside its error contract).
	KindInternal Kind = "internal"
)

// Case is the finer reason within a [Kind] (GLOSSARY: Case). It is a
// closed set, and each Case belongs to one Kind.
type Case string

// Cases of [KindInvalidSearch].
const (
	// CaseMalformedSearch: the arguments are not an object of the declared
	// types.
	CaseMalformedSearch Case = "malformed_search"
	// CaseMissingQuery: query is missing or blank.
	CaseMissingQuery Case = "missing_query"
	// CaseBadPage: page is not a whole number of at least 1.
	CaseBadPage Case = "bad_page"
	// CaseBadSize: size is not a whole number from 1 to 10.
	CaseBadSize Case = "bad_size"
	// CaseUnknownConnector: connectors names a connector that is not
	// configured.
	CaseUnknownConnector Case = "unknown_connector"
)

// Cases of [KindInvalidName].
const (
	// CaseMissingName: name is missing, blank, or not a string.
	CaseMissingName Case = "missing_name"
	// CaseUnqualified: name is not <connector>.<tool>.
	CaseUnqualified Case = "unqualified"
)

// Cases of [KindUnknownTool].
const (
	// CaseNoConnector: the name's connector is not configured.
	CaseNoConnector Case = "no_connector"
	// CaseNotInCatalog: the connector is configured, but its catalog has no
	// such tool.
	CaseNotInCatalog Case = "not_in_catalog"
)

// Cases of [KindInvalidArguments].
const (
	// CaseNotObject: arguments is not a JSON object.
	CaseNotObject Case = "not_object"
	// CaseSchemaMismatch: arguments fail the tool's inputSchema; Detail
	// lists the failures.
	CaseSchemaMismatch Case = "schema_mismatch"
)

// Cases of [KindInternal].
const (
	// CaseCatalog: the catalog could not be read.
	CaseCatalog Case = "catalog"
	// CaseUpstream: upstream failed with an error that is not an
	// *upstream.Error, which its contract rules out.
	CaseUpstream Case = "upstream"
)

// Error is every gateway-side failure (CODING_STANDARDS: Seam errors). It
// is always handled as error; narrow it with [AsError].
type Error struct {
	Kind Kind
	Case Case
	// Tool is the qualified name call_tool was given, if any.
	Tool string
	// Connector is the connector the failure is about, if any.
	Connector string
	// Configured lists the configured connectors, on errors that name an
	// unknown one.
	Configured []string
	// Detail is the offending value, or the schema failures on
	// CaseSchemaMismatch.
	Detail string
	// Err is the cause, if any.
	Err error
}

// Error is technical text for logs: "gateway: <kind> (<case>)[: <tool>][:
// <cause>]", with URLs redacted. What it means to the user comes from
// [Advise].
func (e *Error) Error() string {
	s := "gateway: " + string(e.Kind)
	if e.Case != "" {
		s += " (" + string(e.Case) + ")"
	}
	if e.Tool != "" {
		s += ": " + e.Tool
	}
	if e.Err != nil {
		s += ": " + e.Err.Error()
	}
	return redact.URLQueries(s)
}

// Unwrap returns the cause.
func (e *Error) Unwrap() error { return e.Err }

// AsError narrows err to the gateway [*Error] it carries, if any.
func AsError(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// Advice is a user-facing reading of an error (GLOSSARY: Advice): what went
// wrong, the action that fixes it, and an optional link. It has the shape
// of upstream.Advice, which converts to it.
type Advice struct {
	Summary string
	Action  string
	Link    string
}

// Advise says what e means to the agent and how to fix it. The advice for
// e's Kind applies unless e's Case has its own. Both switches are
// exhaustive, so a new Kind or Case cannot ship without advice.
func Advise(e *Error) Advice {
	if e == nil {
		return Advice{}
	}
	var a Advice
	a.Summary, a.Action = kindAdvice(e)
	if s, act := caseAdvice(e); s != "" {
		a.Summary, a.Action = s, act
	}
	return a
}

const adviseSearch = "Use search_tools to find the tool and its qualified name."

func kindAdvice(e *Error) (summary, action string) {
	switch e.Kind {
	case KindInvalidSearch:
		return "The search_tools arguments are invalid.", "Pass query, and optionally page (≥ 1), size (1–10), and connectors."
	case KindInvalidName:
		return "call_tool needs a qualified tool name such as linear.create_issue.", adviseSearch
	case KindUnknownTool:
		return "There is no tool called " + e.Tool + ".", adviseSearch
	case KindInvalidArguments:
		return "The arguments do not match " + e.Tool + "'s inputSchema.", "Fix the arguments and call again."
	case KindInternal:
		return "Wayfindr failed to handle the request.", "Try again; if it persists, check the daemon log."
	}
	return "", "" // not a Kind constant
}

func caseAdvice(e *Error) (summary, action string) {
	switch e.Case {
	case CaseMalformedSearch:
		return "The search_tools arguments have the wrong types.",
			"query is a string, page and size are integers, and connectors is an array of strings."
	case CaseMissingQuery:
		return "search_tools needs a query.", "Describe what you want to do in query, in words or keywords."
	case CaseBadPage:
		return "page must be a whole number of at least 1, not " + e.Detail + ".", "Omit page for the first page."
	case CaseBadSize:
		return "size must be a whole number from 1 to 10, not " + e.Detail + ".", "Omit size for 5 results per page."
	case CaseUnknownConnector:
		return "No connector is called " + e.Connector + ". Configured connectors: " + list(e.Configured) + ".",
			"Use one of those names, or omit connectors to search them all."
	case CaseMissingName:
		return "call_tool needs name, the qualified name of the tool to call.", adviseSearch
	case CaseUnqualified:
		return e.Tool + " is not a qualified tool name; names look like <connector>.<tool>, for example linear.create_issue.", adviseSearch
	case CaseNoConnector:
		return "There is no tool called " + e.Tool + ": no connector is called " + e.Connector + ".", adviseSearch
	case CaseNotInCatalog:
		return "There is no tool called " + e.Tool + " in the catalog.",
			adviseSearch + " If the connector is listed there as unavailable, fix that first."
	case CaseNotObject:
		return "call_tool's arguments must be a JSON object.", "Pass the tool's arguments as an object matching its inputSchema."
	case CaseSchemaMismatch:
		return "The arguments do not match " + e.Tool + "'s inputSchema:\n" + e.Detail,
			"Fix the arguments and call again; search_tools shows the inputSchema."
	case CaseCatalog:
		return "Wayfindr could not read its tool catalog.", "Try again; if it persists, check the daemon log."
	case CaseUpstream:
		return "Wayfindr failed while calling " + e.Tool + ".", "Try again; if it persists, check the daemon log."
	}
	return "", "" // no Case, or not a Case constant
}

func list(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return strings.Join(names, ", ")
}

// errorResult renders a failure as an isError result. A gateway or
// upstream *Error renders its advice; anything else is a bug, logged and
// rendered as an internal failure.
func (g *Gateway) errorResult(err error) *mcp.CallToolResult {
	var a Advice
	if e, ok := AsError(err); ok {
		a = Advise(e)
		if e.Kind == KindInternal {
			g.log.Error().Err(err).Str("connector", e.Connector).Str("tool", e.Tool).Msg("gateway request failed")
		}
	} else if e, ok := upstream.AsError(err); ok {
		a = Advice(upstream.Advise(e))
		if e.Kind == upstream.KindNeedsAuth && a.Link == "" {
			a.Link = g.link(e.Connector)
		}
	} else {
		g.log.Error().Err(err).Msg("gateway request failed outside the error contract")
		a = Advise(&Error{Kind: KindInternal})
	}
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: render(a)}}}
}

// render is advice as the text of an isError result.
func render(a Advice) string {
	var sb strings.Builder
	sb.WriteString(a.Summary)
	if a.Action != "" {
		sb.WriteString("\nTo fix: " + a.Action)
	}
	if a.Link != "" {
		sb.WriteString("\nLink: " + a.Link)
	}
	return sb.String()
}
