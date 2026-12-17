// Package docsmd reads the public docs site's Markdown for tests that check
// the docs against the code. It is used only from tests.
//
// The docs scope is every *.md under docs/ except docs/internal/, docs/adr/,
// docs/.vitepress/, docs/node_modules/, and docs/CONTEXT.md.
package docsmd

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// Block is one fenced code block.
type Block struct {
	// File is the page's path relative to the repository root, with forward
	// slashes: docs/guide/x.md.
	File string
	// Line is the 1-based line of the opening fence.
	Line int
	// Lang is the info string's first word: toml, sh, json. Empty when the
	// fence names no language.
	Lang string
	// Title is the text inside [...] after the language: "~/.codex/config.toml".
	Title string
	// Body is the block's lines without the fence's indentation, joined with
	// newlines and ending in one.
	Body string
}

// Heading is one ATX heading outside any code block.
type Heading struct {
	File  string
	Line  int // 1-based
	Level int // 1 for "#", 6 for "######"
	Text  string
}

var (
	fenceRE   = regexp.MustCompile("^( *)(`{3,}|~{3,})(.*)$")
	headingRE = regexp.MustCompile(`^(#{1,6})[ \t]+(.*?)(?:[ \t]+#+)?[ \t]*$`)
	titleRE   = regexp.MustCompile(`\[([^\]]*)\]`)
)

var skippedDirs = []string{"docs/internal", "docs/adr", "docs/.vitepress", "docs/node_modules"}

// Root returns the repository root: the nearest directory at or above the
// working directory that holds go.mod.
func Root(tb testing.TB) string {
	tb.Helper()

	dir, err := os.Getwd()

	if err != nil {
		tb.Fatal(err)
	}

	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}

		parent := filepath.Dir(dir)

		if parent == dir {
			tb.Fatal("no go.mod above the working directory")
		}

		dir = parent
	}
}

// Files returns the repository-relative paths of the docs scope, sorted.
func Files(tb testing.TB) []string {
	tb.Helper()

	root := Root(tb)
	var files []string

	err := filepath.WalkDir(filepath.Join(root, "docs"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		rel, err := filepath.Rel(root, path)

		if err != nil {
			return err
		}

		rel = filepath.ToSlash(rel)

		if d.IsDir() {
			for _, skip := range skippedDirs {
				if rel == skip {
					return filepath.SkipDir
				}
			}

			return nil
		}

		if strings.HasSuffix(rel, ".md") && rel != "docs/CONTEXT.md" {
			files = append(files, rel)
		}

		return nil
	})

	if err != nil {
		tb.Fatal(err)
	}

	sort.Strings(files)

	return files
}

// Read returns the text of one page, given its repository-relative path.
func Read(tb testing.TB, file string) string {
	tb.Helper()

	data, err := os.ReadFile(filepath.Join(Root(tb), filepath.FromSlash(file)))

	if err != nil {
		tb.Fatal(err)
	}

	return string(data)
}

// Blocks returns every fenced code block in the docs scope, in file and line
// order.
func Blocks(tb testing.TB) []Block {
	tb.Helper()

	var blocks []Block

	for _, f := range Files(tb) {
		blocks = append(blocks, ParseBlocks(f, Read(tb, f))...)
	}

	return blocks
}

// Headings returns every heading in the docs scope, in file and line order.
func Headings(tb testing.TB) []Heading {
	tb.Helper()

	var headings []Heading

	for _, f := range Files(tb) {
		headings = append(headings, ParseHeadings(f, Read(tb, f))...)
	}

	return headings
}

// Section returns the text of h's section: the lines after the heading up to
// the next heading of the same or a higher level. Sub-headings belong to it.
func Section(tb testing.TB, h Heading) string {
	tb.Helper()

	lines := strings.Split(Read(tb, h.File), "\n")
	end := len(lines)

	for _, other := range ParseHeadings(h.File, strings.Join(lines, "\n")) {
		if other.Line > h.Line && other.Level <= h.Level {
			end = other.Line - 1

			break
		}
	}

	return strings.Join(lines[h.Line:end], "\n")
}

// scan walks the lines of a page once, calling onFence for each code block
// and onLine for each line outside one.
func scan(text string, onFence func(line int, indent, info string, body []string), onLine func(line int, s string)) {
	lines := strings.Split(text, "\n")

	for i := 0; i < len(lines); i++ {
		m := fenceRE.FindStringSubmatch(lines[i])

		if m == nil {
			onLine(i+1, lines[i])

			continue
		}

		indent, marker, info := m[1], m[2], strings.TrimSpace(m[3])
		var body []string
		j := i + 1

		for ; j < len(lines); j++ {
			if closesFence(lines[j], marker) {
				break
			}

			body = append(body, strings.TrimPrefix(lines[j], indent))
		}

		onFence(i+1, indent, info, body)
		i = j
	}
}

// closesFence reports whether line closes a fence opened with marker: the same
// character, at least as long, and nothing after it.
func closesFence(line, marker string) bool {
	trimmed := strings.TrimSpace(line)

	if len(trimmed) < len(marker) {
		return false
	}

	return strings.Trim(trimmed, marker[:1]) == "" && trimmed[0] == marker[0]
}

// ParseBlocks returns the code blocks of one page's text. file is recorded
// on each block.
func ParseBlocks(file, text string) []Block {
	var blocks []Block

	scan(text, func(line int, _, info string, body []string) {
		b := Block{File: file, Line: line}
		lang := info

		if i := strings.IndexAny(info, " \t[{"); i >= 0 {
			lang = info[:i]
		}

		b.Lang = lang

		if m := titleRE.FindStringSubmatch(info); m != nil {
			b.Title = strings.TrimSpace(m[1])
		}

		if len(body) > 0 {
			b.Body = strings.Join(body, "\n") + "\n"
		}

		blocks = append(blocks, b)
	}, func(int, string) {})

	return blocks
}

// ParseHeadings returns the headings of one page's text, skipping lines
// inside code blocks. file is recorded on each heading.
func ParseHeadings(file, text string) []Heading {
	var headings []Heading

	scan(text, func(int, string, string, []string) {}, func(line int, s string) {
		if m := headingRE.FindStringSubmatch(s); m != nil {
			headings = append(headings, Heading{File: file, Line: line, Level: len(m[1]), Text: m[2]})
		}
	})

	return headings
}
