package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
)

// toolDefinition is the subset of mcp.Tool that the catalog indexes.
type toolDefinition struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Annotations struct {
		Title string `json:"title"`
	} `json:"annotations"`
	InputSchema struct {
		Properties map[string]struct {
			Description string `json:"description"`
		} `json:"properties"`
	} `json:"inputSchema"`
}

// NewTool builds a catalog entry from an upstream tool definition. The name,
// title, description, and parameters are parsed from definition; the title
// falls back to annotations.title, as older protocol versions put it there.
// Stores call NewTool when reading rows back, so the parsed fields always
// agree with the stored definition.
func NewTool(connector string, definition json.RawMessage, contentHash []byte) (Tool, error) {
	var d toolDefinition
	if err := json.Unmarshal(definition, &d); err != nil {
		return Tool{}, fmt.Errorf("parse tool definition: %w", err)
	}
	if d.Name == "" {
		return Tool{}, errors.New("parse tool definition: missing name")
	}
	title := d.Title
	if title == "" {
		title = d.Annotations.Title
	}
	var params []Param
	for name, p := range d.InputSchema.Properties {
		params = append(params, Param{Name: name, Description: p.Description})
	}
	sort.Slice(params, func(i, j int) bool { return params[i].Name < params[j].Name })
	return Tool{
		Connector:   connector,
		Name:        d.Name,
		Definition:  definition,
		ContentHash: contentHash,
		Title:       title,
		Description: d.Description,
		Params:      params,
	}, nil
}
