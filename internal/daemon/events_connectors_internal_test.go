package daemon

import (
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/store"
)

// TestConnectorEventsIsOneEventPerChange is an internal test, like
// TestToolEventsIsOneEventPerDiffEntry: connectorEvents is a pure
// function, the decision table of ADR 0027's connector events, so it is
// its own seam. Its effect is covered through the daemon by the tests of
// events_connectors_test.go, which cannot reach the table's empty row: no
// reload of a running config has one, and the startup apply, whose diff
// is all Added, is exactly the row Reload's guard must hold back.
func TestConnectorEventsIsOneEventPerChange(t *testing.T) {
	tests := []struct {
		name string
		in   config.Changes
		want []store.Event
	}{
		{
			name: "an empty Changes makes none",
			in:   config.Changes{},
			want: []store.Event{},
		},
		{
			name: "an unchanged connector makes none",
			in:   config.Changes{Unchanged: []string{"same"}},
			want: []store.Event{},
		},
		{
			name: "one connector in each list, each list kept in the order the diff sorted it",
			in: config.Changes{
				Added:      []string{"added-2", "added-1"},
				URLChanged: []string{"url-2", "url-1"},
				Changed:    []string{"set-2", "set-1"},
				Unchanged:  []string{"same"},
				Removed:    []string{"gone-2", "gone-1"},
			},
			want: []store.Event{
				{Kind: store.EventConnectorAdded, Connector: "added-2", Subject: "added-2"},
				{Kind: store.EventConnectorAdded, Connector: "added-1", Subject: "added-1"},
				{Kind: store.EventConnectorChanged, Connector: "url-2", Subject: "url-2", Detail: `{"url_changed":true}`},
				{Kind: store.EventConnectorChanged, Connector: "url-1", Subject: "url-1", Detail: `{"url_changed":true}`},
				{Kind: store.EventConnectorChanged, Connector: "set-2", Subject: "set-2", Detail: `{"url_changed":false}`},
				{Kind: store.EventConnectorChanged, Connector: "set-1", Subject: "set-1", Detail: `{"url_changed":false}`},
				{Kind: store.EventConnectorRemoved, Connector: "gone-2", Subject: "gone-2"},
				{Kind: store.EventConnectorRemoved, Connector: "gone-1", Subject: "gone-1"},
			},
		},
		{
			name: "a rename is a removal and an addition, the addition first",
			in:   config.Changes{Added: []string{"files"}, Removed: []string{"files"}},
			want: []store.Event{
				{Kind: store.EventConnectorAdded, Connector: "files", Subject: "files"},
				{Kind: store.EventConnectorRemoved, Connector: "files", Subject: "files"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if diff := cmp.Diff(tt.want, connectorEvents(tt.in)); diff != "" {
				t.Errorf("connectorEvents (-want +got):\n%s", diff)
			}
		})
	}
}
