package paths_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/atomicpages/wayfindr/internal/testutil/docsmd"
)

const environmentPage = "docs/reference/paths-and-environment.md"

// TestDocsEnvironmentReferenceListsEveryWayfindrVariable checks
// docs/reference/paths-and-environment.md against the WAYFINDR_* variables the
// code reads, in both directions.
//
// A variable the code reads is a string literal that is exactly a WAYFINDR_
// name, in a non-test .go file under cmd/ or internal/. That finds the
// constants (paths.ConfigEnvVar, secrets.EnvSecretKey) and the places that
// spell a name out (the service's list of variables it passes on). It skips
// internal/testutil, the fakes the test suites run, and skips names in
// comments and in longer strings such as help text. The page names a variable
// by its WAYFINDR_ name anywhere in its text.
func TestDocsEnvironmentReferenceListsEveryWayfindrVariable(t *testing.T) {
	read := wayfindrVariablesInCode(t)

	if len(read) == 0 {
		t.Fatal("found no WAYFINDR_* variables in the code; is the scan broken?")
	}

	documented := map[string]bool{}

	for _, v := range regexp.MustCompile(`\bWAYFINDR_[A-Z][A-Z0-9_]*`).FindAllString(docsmd.Read(t, environmentPage), -1) {
		documented[v] = true
	}

	for _, v := range sortedStrings(read) {
		if !documented[v] {
			t.Errorf("%s does not mention %s, which %s reads", environmentPage, v, read[v])
		}
	}

	for _, v := range sortedStrings(documented) {
		if _, ok := read[v]; !ok {
			t.Errorf("%s mentions %s, which no non-test code reads", environmentPage, v)
		}
	}
}

// wayfindrVariablesInCode maps each WAYFINDR_* name to the first file that
// spells it as a whole string literal.
func wayfindrVariablesInCode(t *testing.T) map[string]string {
	t.Helper()

	root := docsmd.Root(t)
	name := regexp.MustCompile(`^WAYFINDR_[A-Z][A-Z0-9_]*$`)
	out := map[string]string{}
	fset := token.NewFileSet()

	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}

			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)

			if d.IsDir() {
				if rel == "internal/testutil" {
					return filepath.SkipDir
				}

				return nil
			}

			if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
				return nil
			}

			file, err := parser.ParseFile(fset, path, nil, 0)

			if err != nil {
				return err
			}

			ast.Inspect(file, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)

				if !ok || lit.Kind != token.STRING {
					return true
				}

				if v, err := strconv.Unquote(lit.Value); err == nil && name.MatchString(v) {
					if _, seen := out[v]; !seen {
						out[v] = rel
					}
				}

				return true
			})

			return nil
		})

		if err != nil {
			t.Fatal(err)
		}
	}

	return out
}

func sortedStrings[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))

	for k := range m {
		out = append(out, k)
	}

	sort.Strings(out)

	return out
}
