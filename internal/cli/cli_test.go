package cli

import (
	"bytes"
	"runtime"
	"strings"
	"testing"
)

func TestVersionPrintsVersionCommitAndGoVersion(t *testing.T) {
	version, commit = "1.2.3", "abc1234"
	t.Cleanup(func() { version, commit = "dev", "unknown" })

	var stdout, stderr bytes.Buffer
	code := Run([]string{"version"}, &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr.String())
	}
	want := "wayfindr 1.2.3 (commit abc1234, " + runtime.Version() + ")\n"
	if got := stdout.String(); got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
}

func TestValidLogLevelIsAccepted(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Run([]string{"--log-level", "debug", "version"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr.String())
	}
}

func TestInvalidLogLevelFails(t *testing.T) {
	for _, level := range []string{"bogus", "5", ""} {
		t.Run(level, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := Run([]string{"--log-level", level, "version"}, &stdout, &stderr)

			if code == 0 {
				t.Fatalf("exit code = 0, want non-zero; stdout: %s", stdout.String())
			}
			if msg := stderr.String(); !strings.Contains(msg, "--log-level") || !strings.Contains(msg, `"`+level+`"`) {
				t.Errorf("stderr = %q, want it to name --log-level and the bad value", msg)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want empty: the command must not run", stdout.String())
			}
		})
	}
}
