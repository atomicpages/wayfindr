package docsmd

import (
	"testing"

	"github.com/google/go-cmp/cmp"
)

const sample = "# Title\n" +
	"\n" +
	"1. Step:\n" +
	"\n" +
	"   ```toml [~/.codex/config.toml]\n" +
	"   [a]\n" +
	"   # not a heading\n" +
	"   ```\n" +
	"\n" +
	"## Sub `x`\n" +
	"\n" +
	"````md\n" +
	"```sh\n" +
	"inner\n" +
	"```\n" +
	"````\n" +
	"\n" +
	"```\n" +
	"bare\n" +
	"```\n"

func TestParseBlocks(t *testing.T) {
	got := ParseBlocks("docs/x.md", sample)
	want := []Block{
		{File: "docs/x.md", Line: 5, Lang: "toml", Title: "~/.codex/config.toml", Body: "[a]\n# not a heading\n"},
		{File: "docs/x.md", Line: 12, Lang: "md", Body: "```sh\ninner\n```\n"},
		{File: "docs/x.md", Line: 18, Body: "bare\n"},
	}

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("blocks mismatch (-want +got):\n%s", diff)
	}
}

func TestParseHeadingsSkipsCodeBlocks(t *testing.T) {
	got := ParseHeadings("docs/x.md", sample)
	want := []Heading{
		{File: "docs/x.md", Line: 1, Level: 1, Text: "Title"},
		{File: "docs/x.md", Line: 10, Level: 2, Text: "Sub `x`"},
	}

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("headings mismatch (-want +got):\n%s", diff)
	}
}

func TestFilesExcludesInternalPages(t *testing.T) {
	for _, f := range Files(t) {
		for _, skip := range []string{"docs/internal/", "docs/adr/", "docs/.vitepress/", "docs/CONTEXT.md"} {
			if len(f) >= len(skip) && f[:len(skip)] == skip {
				t.Errorf("%s is outside the docs scope", f)
			}
		}
	}
}
