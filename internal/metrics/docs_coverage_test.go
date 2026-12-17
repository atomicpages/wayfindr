package metrics_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/atomicpages/wayfindr/internal/testutil/docsmd"
)

// TestDocsMetricsReferenceListsEveryInstrument checks
// docs/reference/metrics.md against the instrument names in
// internal/metrics/metrics.go, in both directions: every const whose name
// starts with "name" (nameCalls = "wayfindr.calls") appears on the page as
// `wayfindr.calls` in backticks, and every backticked `wayfindr.<x>` on the
// page, with or without a trailing {labels} selector, is one of the consts.
func TestDocsMetricsReferenceListsEveryInstrument(t *testing.T) {
	root := docsmd.Root(t)
	code := instrumentNames(t, filepath.Join(root, "internal", "metrics", "metrics.go"))

	if len(code) == 0 {
		t.Fatal("found no name* constants in internal/metrics/metrics.go; did they move?")
	}

	documented := map[string]bool{}
	page := docsmd.Read(t, "docs/reference/metrics.md")

	for _, m := range regexp.MustCompile("`(wayfindr\\.[a-z0-9_.]+)(?:\\{[^`]*\\})?`").FindAllStringSubmatch(page, -1) {
		documented[m[1]] = true
	}

	for _, name := range sortedNames(code) {
		if !documented[name] {
			t.Errorf("docs/reference/metrics.md does not mention `%s` (const %s)", name, code[name])
		}
	}

	for _, name := range sortedNames(documented) {
		if _, ok := code[name]; !ok {
			t.Errorf("docs/reference/metrics.md names `%s`, which is not an instrument in internal/metrics/metrics.go", name)
		}
	}
}

// instrumentNames returns the string value of each const named name* in the
// file, mapped to the const's name.
func instrumentNames(t *testing.T, path string) map[string]string {
	t.Helper()

	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)

	if err != nil {
		t.Fatal(err)
	}

	out := map[string]string{}

	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)

		if !ok || gen.Tok != token.CONST {
			continue
		}

		for _, spec := range gen.Specs {
			vs := spec.(*ast.ValueSpec)

			for i, id := range vs.Names {
				if !strings.HasPrefix(id.Name, "name") || i >= len(vs.Values) {
					continue
				}

				lit, ok := vs.Values[i].(*ast.BasicLit)

				if !ok || lit.Kind != token.STRING {
					continue
				}

				val, err := strconv.Unquote(lit.Value)

				if err != nil {
					t.Fatal(err)
				}

				out[val] = id.Name
			}
		}
	}

	return out
}

func sortedNames[V any](m map[string]V) []string {
	names := make([]string, 0, len(m))

	for n := range m {
		names = append(names, n)
	}

	sort.Strings(names)

	return names
}
