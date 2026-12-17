package config_test

import (
	"encoding"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/atomicpages/wayfindr/internal/config"
	"github.com/atomicpages/wayfindr/internal/testutil/docsmd"
)

const configReferencePage = "docs/reference/configuration.md"

// TestDocsConfigReferenceCoversEveryKey checks docs/reference/configuration.md
// against the toml tags of config.Config, in both directions.
//
// The struct gives tables and keys by path, a map of tables as a <name>
// segment: server.oauth, connectors.<name>.auth.grant. A key whose type is not
// a table (a string, a list, a map of strings, a duration) is a leaf.
//
// The page names a table with a heading that starts with it in brackets and
// backticks: ## `[connectors.<name>.auth]`. It names a key of that table in
// two ways, both inside the table's own section, which is the lines under its
// heading minus the sections of nested tables:
//
//   - a heading made only of the key in backticks, or several joined by "and":
//     ### `listen`, ### `interval` and `timeout`;
//   - a row of a table whose first column is headed "Key", with the key in
//     backticks in its first cell.
//
// Forward: every table has a heading, and every leaf is named. Reverse: every
// table heading is a table of the struct, and every key the page names is a
// leaf of its table or one of its child tables (the auth table's `assertion`
// row). Add a toml field without documenting it, or document a key the struct
// lacks, and this fails.
func TestDocsConfigReferenceCoversEveryKey(t *testing.T) {
	tables := map[string][]string{} // table path -> its leaf keys
	collectConfigKeys(t, reflect.TypeFor[config.Config](), "", tables)

	page := parseConfigPage(t)

	for _, table := range sortedKeys(tables) {
		if table == "" {
			continue
		}

		if _, ok := page.tables[table]; !ok {
			t.Errorf("%s has no heading `[%s]`", configReferencePage, table)
		}
	}

	for _, table := range sortedKeys(page.tables) {
		if _, ok := tables[table]; !ok {
			t.Errorf("%s:%d: heading `[%s]` is not a table of config.Config", configReferencePage, page.tables[table], table)
		}
	}

	for _, table := range sortedKeys(tables) {
		if table == "" {
			continue
		}

		for _, key := range tables[table] {
			if _, ok := page.keys[table][key]; !ok {
				t.Errorf("%s: `[%s]` key %q is in config.Config but not named in its section", configReferencePage, table, key)
			}
		}
	}

	for _, table := range sortedKeys(page.keys) {
		for _, key := range sortedKeys(page.keys[table]) {
			_, isTable := tables[table+"."+key]

			if !slices.Contains(tables[table], key) && !isTable {
				t.Errorf("%s:%d: `[%s]` section names key %q, which config.Config does not have", configReferencePage, page.keys[table][key], table, key)
			}
		}
	}
}

var textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()

// collectConfigKeys records the table at path and its leaf keys, then recurses
// into the tables below it.
func collectConfigKeys(t *testing.T, typ reflect.Type, path string, tables map[string][]string) {
	t.Helper()

	tables[path] = nil

	for i := range typ.NumField() {
		f := typ.Field(i)

		if !f.IsExported() {
			continue
		}

		name, _, _ := strings.Cut(f.Tag.Get("toml"), ",")

		if name == "-" {
			continue
		}

		if name == "" {
			t.Fatalf("%s.%s has no toml tag; the docs check reads the tags", typ.Name(), f.Name)
		}

		child := name

		if path != "" {
			child = path + "." + name
		}

		ft := f.Type

		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}

		// A map of tables is a <name> segment: connectors.<name>.
		if ft.Kind() == reflect.Map {
			elem := ft.Elem()

			for elem.Kind() == reflect.Pointer {
				elem = elem.Elem()
			}

			if elem.Kind() == reflect.Struct && !isText(elem) {
				collectConfigKeys(t, elem, child+".<name>", tables)

				continue
			}
		}

		if ft.Kind() == reflect.Struct && !isText(ft) {
			collectConfigKeys(t, ft, child, tables)

			continue
		}

		tables[path] = append(tables[path], name)
	}
}

func isText(t reflect.Type) bool {
	return t.Implements(textUnmarshaler) || reflect.PointerTo(t).Implements(textUnmarshaler)
}

type configPage struct {
	tables map[string]int            // table path -> line of its heading
	keys   map[string]map[string]int // table path -> key -> line it is named on
}

var (
	tableHeadingRE = regexp.MustCompile("^`\\[([^\\]]+)\\]`")
	keyHeadingRE   = regexp.MustCompile("^`[a-z_]+`( and `[a-z_]+`)*$")
	backtickedRE   = regexp.MustCompile("`([a-z_]+)`")
	keyRowRE       = regexp.MustCompile("^\\|\\s*`([a-z_]+)`\\s*\\|")
)

// parseConfigPage reads which tables and keys the page names, and where.
func parseConfigPage(t *testing.T) configPage {
	t.Helper()

	page := configPage{tables: map[string]int{}, keys: map[string]map[string]int{}}
	headings := map[int]docsmd.Heading{}

	for _, h := range docsmd.Headings(t) {
		if h.File == configReferencePage {
			headings[h.Line] = h
		}
	}

	type open struct {
		path  string
		level int
	}

	var (
		stack    []open
		inKeyTab bool
	)

	name := func(table, key string, line int) {
		if page.keys[table] == nil {
			page.keys[table] = map[string]int{}
		}

		if _, ok := page.keys[table][key]; !ok {
			page.keys[table][key] = line
		}
	}

	current := func() string {
		if len(stack) == 0 {
			return ""
		}

		return stack[len(stack)-1].path
	}

	// The lines outside code blocks: a table row is never inside a fence.
	inFence := fencedLines(docsmd.Read(t, configReferencePage))

	for i, line := range strings.Split(docsmd.Read(t, configReferencePage), "\n") {
		n := i + 1

		if inFence[n] {
			continue
		}

		if h, ok := headings[n]; ok {
			inKeyTab = false

			for len(stack) > 0 && stack[len(stack)-1].level >= h.Level {
				stack = stack[:len(stack)-1]
			}

			if m := tableHeadingRE.FindStringSubmatch(h.Text); m != nil {
				stack = append(stack, open{path: m[1], level: h.Level})

				if _, ok := page.tables[m[1]]; !ok {
					page.tables[m[1]] = n
				}
			} else if keyHeadingRE.MatchString(h.Text) && current() != "" {
				for _, m := range backtickedRE.FindAllStringSubmatch(h.Text, -1) {
					name(current(), m[1], n)
				}
			}

			continue
		}

		switch {
		case !strings.HasPrefix(line, "|"):
			inKeyTab = false
		case isKeyHeaderRow(line):
			inKeyTab = true
		case inKeyTab && current() != "":
			if m := keyRowRE.FindStringSubmatch(line); m != nil {
				name(current(), m[1], n)
			}
		}
	}

	return page
}

// isKeyHeaderRow reports whether line is a table header whose first column is
// "Key".
func isKeyHeaderRow(line string) bool {
	cells := strings.Split(line, "|")

	return len(cells) > 1 && strings.TrimSpace(cells[1]) == "Key"
}

// fencedLines returns the 1-based numbers of the lines inside or on a code
// fence of text.
func fencedLines(text string) map[int]bool {
	out := map[int]bool{}
	var open string

	for i, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)

		switch {
		case open == "" && (strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")):
			open = trimmed[:3]
			out[i+1] = true
		case open != "":
			out[i+1] = true

			if strings.HasPrefix(trimmed, open) && strings.Trim(trimmed, open[:1]) == "" {
				open = ""
			}
		}
	}

	return out
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))

	for k := range m {
		keys = append(keys, k)
	}

	sort.Strings(keys)

	return keys
}
