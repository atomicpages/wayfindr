package store

import (
	"encoding/json"
	"testing"

	"github.com/google/go-cmp/cmp"
)

// TestChangedFields is a table for changedFields, an unexported pure
// function that is the decision table of what a change of definition
// differed in (ADR 0027): definitions in, the list of changes out, with no
// state and no I/O. So it is tested here directly, as the clearest spec of
// the rules; the shared suite covers the rules' effect through ApplySync
// (storetest, ApplySyncAfterUpgradeReportsWhatChanged).
func TestChangedFields(t *testing.T) {
	def := func(s string) json.RawMessage { return json.RawMessage(s) }

	tests := []struct {
		name     string
		previous json.RawMessage
		next     json.RawMessage
		want     []string
	}{
		{"the same definition", def(`{"name":"x","description":"d"}`), def(`{"name":"x","description":"d"}`), nil},
		{"the same fields, spaced and ordered otherwise",
			def(`{"name":"x","description":"d"}`), def(`{ "description" : "d" , "name" : "x" }`), []string{ChangeOther}},
		{"the title", def(`{"name":"x"}`), def(`{"name":"x","title":"X"}`), []string{ChangeTitle}},
		{"the description", def(`{"name":"x","description":"a"}`), def(`{"name":"x","description":"b"}`), []string{ChangeDescription}},
		{"a required list added",
			def(`{"name":"x","inputSchema":{"type":"object"}}`),
			def(`{"name":"x","inputSchema":{"type":"object","required":["q"]}}`),
			[]string{ChangeRequired}},
		{"a required list reordered",
			def(`{"name":"x","inputSchema":{"type":"object","required":["b","a"]}}`),
			def(`{"name":"x","inputSchema":{"type":"object","required":["a","b"]}}`),
			[]string{ChangeRequired}},
		{"the input schema, its required list apart",
			def(`{"name":"x","inputSchema":{"type":"object","required":["q"],"properties":{"q":{"type":"string"}}}}`),
			def(`{"name":"x","inputSchema":{"type":"object","required":["q"],"properties":{"q":{"type":"integer"}}}}`),
			[]string{ChangeInputSchema}},
		{"the input schema and its required list, in that order",
			def(`{"name":"x","inputSchema":{"type":"object","required":["q"]}}`),
			def(`{"name":"x","inputSchema":{"type":"object","required":["r"],"properties":{"r":{}}}}`),
			[]string{ChangeInputSchema, ChangeRequired}},
		{"an input schema whose keys are ordered otherwise: no field differs, so the bytes alone are other",
			def(`{"name":"x","inputSchema":{"type":"object","required":["q"],"properties":{"q":{"type":"string"}}}}`),
			def(`{"name":"x","inputSchema":{"properties":{"q":{"type":"string"}},"required":["q"],"type":"object"}}`),
			[]string{ChangeOther}},
		{"a nested description in the input schema",
			def(`{"name":"x","inputSchema":{"properties":{"q":{"description":"a"}}}}`),
			def(`{"name":"x","inputSchema":{"properties":{"q":{"description":"b"}}}}`),
			[]string{ChangeInputSchema}},
		{"a title and schema limits beyond float64 integer precision",
			def(`{"name":"x","inputSchema":{"minimum":9007199254740992},"outputSchema":{"maximum":9007199254740992}}`),
			def(`{"name":"x","title":"X","inputSchema":{"minimum":9007199254740993},"outputSchema":{"maximum":9007199254740993}}`),
			[]string{ChangeTitle, ChangeInputSchema, ChangeOutputSchema}},
		{"the annotations", def(`{"name":"x"}`), def(`{"name":"x","annotations":{"readOnlyHint":true}}`), []string{ChangeAnnotations}},
		{"an output schema added", def(`{"name":"x"}`), def(`{"name":"x","outputSchema":{"type":"object"}}`), []string{ChangeOutputSchema}},
		{"a field outside the named ones", def(`{"name":"x"}`), def(`{"name":"x","_meta":{"a":1}}`), []string{ChangeOther}},
		{"a field outside the named ones removed", def(`{"name":"x","_meta":{"a":1}}`), def(`{"name":"x"}`), []string{ChangeOther}},
		{"every field at once, in a fixed order, other last",
			def(`{"name":"x","title":"a","description":"a","inputSchema":{"type":"object","required":["a"]},"annotations":{"title":"a"},"outputSchema":{"type":"object"}}`),
			def(`{"name":"x","title":"b","description":"b","inputSchema":{"type":"array","required":["b"]},"annotations":{"readOnlyHint":true},"outputSchema":{"type":"array"},"_meta":{}}`),
			[]string{ChangeTitle, ChangeDescription, ChangeInputSchema, ChangeRequired, ChangeAnnotations, ChangeOutputSchema, ChangeOther}},
		{"a null field and an absent one read alike, so the bytes alone differ",
			def(`{"name":"x","title":null}`), def(`{"name":"x"}`), []string{ChangeOther}},
		{"an input schema that is not an object, changed", def(`{"name":"x","inputSchema":true}`), def(`{"name":"x","inputSchema":false}`), []string{ChangeInputSchema}},
		{"an input schema that is not an object, the same", def(`{"name":"x","inputSchema":true}`), def(`{"name":"x","inputSchema":true}`), nil},
		{"bytes that are not JSON", def(`{`), def(`{"name":"x"}`), []string{ChangeOther}},
		{"bytes that are not JSON, the same", def(`{`), def(`{`), nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if diff := cmp.Diff(tt.want, changedFields(tt.previous, tt.next)); diff != "" {
				t.Errorf("changedFields (-want +got):\n%s", diff)
			}
		})
	}
}
