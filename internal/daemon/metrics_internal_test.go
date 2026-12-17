package daemon

import (
	"testing"
)

// The daemon's seams can't reach this case, so it is the one internal test
// left: toolCounts leaves out a connector the running config no longer
// names, which a sync that was still running when its connector was removed
// may write back. synced checks the config before it writes, and removed
// runs after, so the write-back window sits between the two lock
// acquisitions and no test through the public interface can hold it open.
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
