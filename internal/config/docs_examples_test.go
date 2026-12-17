package config_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/testutil/docsmd"
)

// TestDocsTOMLExamplesParse checks the public docs against the parser: every
// ```toml block with no title, or a title naming wayfindr.toml or
// .wayfindr.toml, must be a whole config that [config.Parse] accepts (or, when
// the block or its title mentions .wayfindr.toml, a project scope that
// [config.ParseScope] accepts). A block titled with another tool's file, such
// as ~/.codex/config.toml, is skipped. Show a fragment as a whole config with
// its context lines unmarked and the point marked `# [!code focus]`.
func TestDocsTOMLExamplesParse(t *testing.T) {
	checked := 0

	for _, b := range docsmd.Blocks(t) {
		if b.Lang != "toml" || !isWayfindrConfig(b.Title) {
			continue
		}

		checked++

		t.Run(fmt.Sprintf("%s:%d", b.File, b.Line), func(t *testing.T) {
			var err error

			if strings.Contains(b.Title, ".wayfindr.toml") || strings.Contains(b.Body, ".wayfindr.toml") {
				_, err = config.ParseScope([]byte(b.Body))
			} else {
				_, err = config.Parse([]byte(b.Body), config.Options{DataDir: t.TempDir(), HomeDir: func() (string, error) { return "/home/docs", nil }})
			}

			if err != nil {
				t.Errorf("%s:%d: %v", b.File, b.Line, err)
			}
		})
	}

	if checked == 0 {
		t.Fatal("no toml blocks found in docs; is the walk broken?")
	}
}

// isWayfindrConfig reports whether a toml block's title says it is a Wayfindr
// file: no title, or wayfindr.toml / .wayfindr.toml.
func isWayfindrConfig(title string) bool {
	return title == "" || strings.Contains(title, "wayfindr.toml")
}
