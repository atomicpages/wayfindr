package gateway

import (
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Names of the meta-tools (GLOSSARY: Meta-tools).
const (
	toolSearch = "search_tools"
	toolCall   = "call_tool"
)

// search_tools paging (prd.md, "Client-facing tools").
const (
	defaultSize = 5
	maxSize     = 10
)

func searchToolsTool() *mcp.Tool {
	return &mcp.Tool{
		Name:  toolSearch,
		Title: "Search tools",
		Description: "Find tools across every connected MCP server by natural language or keywords. " +
			"Returns full tool definitions (qualified name, description, inputSchema); call one with call_tool. " +
			"Connectors that cannot be used right now are listed under unavailable, with how to fix them.",
		InputSchema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "query": {"type": "string", "description": "What you want to do, in natural language or keywords."},
    "page": {"type": "integer", "minimum": 1, "default": 1, "description": "1-based page of results."},
    "size": {"type": "integer", "minimum": 1, "maximum": 10, "default": 5, "description": "Results per page."},
    "connectors": {"type": "array", "items": {"type": "string"}, "description": "Only search these connectors. Omit to search all."}
  },
  "required": ["query"]
}`),
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(bool)},
	}
}

func callToolTool() *mcp.Tool {
	return &mcp.Tool{
		Name:  toolCall,
		Title: "Call tool",
		Description: "Call a tool found with search_tools. name is its qualified name (<connector>.<tool>); " +
			"arguments must match the tool's inputSchema. Returns the tool's result unchanged.",
		InputSchema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "name": {"type": "string", "description": "Qualified tool name from search_tools, e.g. linear.create_issue."},
    "arguments": {"type": "object", "description": "The tool's arguments, matching its inputSchema."}
  },
  "required": ["name"]
}`),
	}
}
