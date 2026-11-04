package store_test

import (
	"encoding/json"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/store"
)

func TestNewToolParsesDefinition(t *testing.T) {
	hash := []byte{0xab, 0xcd}
	tests := []struct {
		name string
		def  string
		want store.Tool
	}{
		{
			name: "title, description and params sorted by name",
			def: `{"name":"create_issue","title":"Create issue","description":"Creates an issue.",
				"inputSchema":{"type":"object","properties":{
					"title":{"type":"string","description":"Issue title"},
					"assignee":{"type":"string"}}}}`,
			want: store.Tool{
				Name: "create_issue", Title: "Create issue", Description: "Creates an issue.",
				Params: []store.Param{{Name: "assignee"}, {Name: "title", Description: "Issue title"}},
			},
		},
		{
			name: "title falls back to annotations.title",
			def:  `{"name":"list","annotations":{"title":"List things"},"inputSchema":{"type":"object"}}`,
			want: store.Tool{Name: "list", Title: "List things"},
		},
		{
			name: "top-level title wins over annotations.title",
			def:  `{"name":"list","title":"Top","annotations":{"title":"Annotated"},"inputSchema":{"type":"object"}}`,
			want: store.Tool{Name: "list", Title: "Top"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := store.NewTool("linear", json.RawMessage(tt.def), hash)
			if err != nil {
				t.Fatalf("NewTool: %v", err)
			}
			tt.want.Connector = "linear"
			tt.want.Definition = json.RawMessage(tt.def)
			tt.want.ContentHash = hash
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("NewTool mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestNewToolRejectsInvalidDefinitions(t *testing.T) {
	tests := []struct {
		name string
		def  string
	}{
		{"not JSON", `{"name":`},
		{"missing name", `{"description":"x"}`},
		{"not an object", `["create_issue"]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := store.NewTool("linear", json.RawMessage(tt.def), nil); err == nil {
				t.Fatal("NewTool: err = nil, want error")
			}
		})
	}
}
