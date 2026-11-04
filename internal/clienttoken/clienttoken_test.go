package clienttoken_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"testing"

	"github.com/atomicpages/wayfindr/internal/clienttoken"
	"github.com/atomicpages/wayfindr/internal/paths"
)

func env(vars map[string]string) paths.Env {
	return paths.Env{
		Getenv:  func(k string) string { return vars[k] },
		HomeDir: func() (string, error) { return "", errors.New("no home in tests") },
	}
}

func TestRead(t *testing.T) {
	tests := []struct {
		name    string
		vars    map[string]string
		file    *string // nil means the token file is absent
		want    string
		wantErr error
	}{
		{name: "file only", file: ptr("wf_fromfile"), want: "wf_fromfile"},
		{name: "file whitespace trimmed", file: ptr("  wf_fromfile\n"), want: "wf_fromfile"},
		{
			name: "env beats file",
			vars: map[string]string{clienttoken.EnvVar: "wf_fromenv"},
			file: ptr("wf_fromfile"),
			want: "wf_fromenv",
		},
		{
			name: "env without file",
			vars: map[string]string{clienttoken.EnvVar: "wf_fromenv"},
			want: "wf_fromenv",
		},
		{name: "no env and no file", wantErr: fs.ErrNotExist},
		{name: "empty file", file: ptr(" \n"), wantErr: clienttoken.ErrEmpty},
		{
			name:    "whitespace-only env",
			vars:    map[string]string{clienttoken.EnvVar: "  "},
			file:    ptr("wf_fromfile"),
			wantErr: clienttoken.ErrEmpty,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := paths.Paths{DataDir: t.TempDir()}
			if tt.file != nil {
				if err := os.WriteFile(p.ClientTokenFile(), []byte(*tt.file), paths.SecretFileMode); err != nil {
					t.Fatal(err)
				}
			}
			got, err := clienttoken.Read(context.Background(), env(tt.vars), p)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("Read error = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Read: %v", err)
			}
			if got != tt.want {
				t.Errorf("Read = %q, want %q", got, tt.want)
			}
		})
	}
}

func ptr(s string) *string { return &s }
