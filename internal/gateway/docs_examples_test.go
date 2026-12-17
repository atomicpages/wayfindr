package gateway

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/atomicpages/wayfindr/internal/testutil/docsmd"
)

// docsJSONPages are the pages whose ```json blocks show meta-tool traffic.
var docsJSONPages = map[string]bool{
	"docs/reference/meta-tools.md": true,
	"docs/guide/search.md":         true,
	"docs/learn/search.md":         true,
	"docs/learn/credentials.md":    true,
}

// TestDocsJSONExamplesDecodeIntoGatewayTypes checks the meta-tool pages' json
// blocks by shape, each with unknown fields refused:
//
//   - {"name", "arguments"}: a tools/call request. search_tools' arguments
//     decode into searchArgs and call_tool's into callArgs.
//   - {"tools", "has_more"}: a search_tools result, as searchResponse, with
//     each tool a brief entry (briefEntry) or an upstream definition (mcp.Tool).
//   - {"warnings"}: the warnings member of a result, as []Warning.
//   - {"name", "summary"}: one detail=brief entry, as briefEntry.
//   - {"content"} or {"resultType"}: a tools/call result, as mcp.CallToolResult.
//   - {"type": "object", "properties"}: the input schema of search_tools or
//     call_tool, which must equal the schema the gateway serves.
//
// A block of any other shape fails. Give a payload this cannot type a title,
// such as ```json [Cursor: ~/.cursor/mcp.json]: titled blocks are skipped.
func TestDocsJSONExamplesDecodeIntoGatewayTypes(t *testing.T) {
	checked := 0

	for _, b := range docsmd.Blocks(t) {
		if b.Lang != "json" || b.Title != "" || !docsJSONPages[b.File] {
			continue
		}

		checked++

		t.Run(fmt.Sprintf("%s:%d", b.File, b.Line), func(t *testing.T) {
			if err := checkDocsJSON(b.Body); err != nil {
				t.Errorf("%s:%d: %v", b.File, b.Line, err)
			}
		})
	}

	if checked == 0 {
		t.Fatal("no json blocks found in the meta-tool pages; is the walk broken?")
	}
}

func checkDocsJSON(body string) error {
	var members map[string]json.RawMessage

	if err := json.Unmarshal([]byte(body), &members); err != nil {
		return fmt.Errorf("not a JSON object: %w", err)
	}

	_, hasName := members["name"]
	_, hasArgs := members["arguments"]
	_, hasTools := members["tools"]
	_, hasHasMore := members["has_more"]
	_, hasSummary := members["summary"]
	_, hasProps := members["properties"]
	_, hasContent := members["content"]
	_, hasResultType := members["resultType"]
	_, hasWarnings := members["warnings"]

	switch {
	case hasName && hasArgs:
		return checkCallRequest(body)
	case hasTools && hasHasMore:
		return checkSearchResult(body)
	case hasWarnings && len(members) == 1:
		var v struct {
			Warnings []Warning `json:"warnings"`
		}

		return decodeStrict(body, &v)
	case hasName && hasSummary:
		return decodeStrict(body, new(briefEntry))
	case hasContent || hasResultType:
		return checkToolResult(body, hasResultType)
	case hasProps:
		return checkInputSchema(body)
	default:
		return fmt.Errorf("a json block of an unrecognised shape (keys %v): give it a title if it is not meta-tool traffic", keys(members))
	}
}

func checkCallRequest(body string) error {
	var req struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}

	if err := decodeStrict(body, &req); err != nil {
		return err
	}

	switch req.Name {
	case toolSearch:
		return decodeStrict(string(req.Arguments), new(searchArgs))
	case toolCall:
		var a callArgs

		if err := decodeStrict(string(req.Arguments), &a); err != nil {
			return fmt.Errorf("%s arguments: %w", toolCall, err)
		}

		if _, ok := a.Name.(string); !ok {
			return fmt.Errorf("%s arguments: name must be a string, not %T", toolCall, a.Name)
		}

		return nil
	default:
		return fmt.Errorf("tools/call names %q, which is neither %s nor %s", req.Name, toolSearch, toolCall)
	}
}

func checkSearchResult(body string) error {
	var res searchResponse

	if err := decodeStrict(body, &res); err != nil {
		return err
	}

	for i, raw := range res.Tools {
		var probe map[string]json.RawMessage

		if err := json.Unmarshal(raw, &probe); err != nil {
			return fmt.Errorf("tools[%d]: %w", i, err)
		}

		var err error

		if _, brief := probe["summary"]; brief {
			err = decodeStrict(string(raw), new(briefEntry))
		} else {
			err = decodeStrict(string(raw), new(mcp.Tool))
		}

		if err != nil {
			return fmt.Errorf("tools[%d]: %w", i, err)
		}
	}

	return nil
}

func checkToolResult(body string, wantInputRequired bool) error {
	var res mcp.CallToolResult

	if err := decodeStrict(body, &res); err != nil {
		return err
	}

	if wantInputRequired && (len(res.InputRequests) == 0 || res.RequestState == "") {
		return fmt.Errorf("an input_required result carries inputRequests and requestState")
	}

	return nil
}

// checkInputSchema compares a block with the input schema of the meta-tool it
// shows: the one with a query property is search_tools', the one with a name
// property is call_tool's.
func checkInputSchema(body string) error {
	var doc struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}

	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		return err
	}

	tool := callToolTool()

	if _, ok := doc.Properties["query"]; ok {
		tool = searchToolsTool()
	}

	var want, got any

	if err := json.Unmarshal(tool.InputSchema.(json.RawMessage), &want); err != nil {
		return err
	}

	if err := json.Unmarshal([]byte(body), &got); err != nil {
		return err
	}

	if diff := cmp.Diff(want, got); diff != "" {
		return fmt.Errorf("the schema differs from %s's inputSchema (-gateway +docs):\n%s", tool.Name, diff)
	}

	return nil
}

func decodeStrict(s string, v any) error {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.DisallowUnknownFields()

	if err := dec.Decode(v); err != nil {
		return err
	}

	if dec.More() {
		return fmt.Errorf("trailing data after the JSON value")
	}

	return nil
}

func keys(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))

	for k := range m {
		out = append(out, k)
	}

	return out
}
