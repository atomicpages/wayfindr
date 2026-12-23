package daemon

import (
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/atomicpages/wayfindr/internal/metrics"
	"github.com/atomicpages/wayfindr/internal/store"
)

// The daemon's seams can't reach this case, so it is an internal test:
// toolCounts leaves out a connector the running config no longer names,
// which a sync that was still running when its connector was removed may
// write back. synced checks the config before it writes, and removed runs
// after, so the write-back window sits between the two lock acquisitions
// and no test through the public interface can hold it open.
func TestToolCountsLeaveOutAConnectorTheConfigNoLongerNames(t *testing.T) {
	m := &operatorMetrics{
		configured: func(name string) bool { return name == "files" },
		tools:      map[string]int{},
	}

	m.toolsMu.Lock()
	m.tools["files"] = 4
	m.tools["gone"] = 7 // written back after "gone" was removed
	m.toolsMu.Unlock()

	got := m.toolCounts()

	if len(got) != 1 || got["files"] != 4 {
		t.Errorf("toolCounts = %v, want only files: 4", got)
	}
}

// TestConvertReadsTheCallLabelsAlone is the other internal test. convert
// is a pure function, a decision table of design §7.8 step 13 (Calls), so
// it is its own seam; its effect is covered through the daemon by
// TestMetricsLabelCallsWithConfiguredNamesOnly and
// TestMetricsOfACapturedCallAreWhatTheyWere. It pins the type as well as
// the rules: the metrics take a callLabels, the six fields countedCalls
// picks off a row, and could not be handed a store.Call, with its sealed
// payloads and fingerprints, even by mistake (ADR 0026).
func TestConvertReadsTheCallLabelsAlone(t *testing.T) {
	m := &operatorMetrics{configured: func(name string) bool { return name == "files" }}

	upstream := time.Millisecond

	tests := []struct {
		name string
		in   callLabels
		want metrics.Call
	}{
		{
			name: "a configured connector, once dispatched",
			in:   callLabels{Connector: "files", Tool: "echo", TokenName: "default", Result: store.CallOK, Duration: &upstream},
			want: metrics.Call{Connector: "files", Tool: "echo", Token: "default", Result: "ok", Duration: &upstream},
		},
		{
			name: "refused before the upstream: no tool, and no time",
			in:   callLabels{Connector: "files", Tool: "nope", TokenName: "default", Result: store.CallRejected, ErrorKind: "unknown_tool"},
			want: metrics.Call{Connector: "files", Tool: unknownLabel, Token: "default", Result: "rejected", ErrorKind: "unknown_tool"},
		},
		{
			name: "a connector the config doesn't name, and no token",
			in:   callLabels{Connector: "bogus", Tool: "echo", Result: store.CallRejected, ErrorKind: "unknown_tool"},
			want: metrics.Call{Connector: unknownLabel, Tool: unknownLabel, Token: unknownLabel, Result: "rejected", ErrorKind: "unknown_tool"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if diff := cmp.Diff(tt.want, m.convert(tt.in)); diff != "" {
				t.Errorf("convert (-want +got):\n%s", diff)
			}
		})
	}
}
