package cli

import (
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/atomicpages/wayfindr/internal/testutil/docsmd"
)

const cliReferencePage = "docs/reference/cli.md"

// TestDocsCLIReferenceCoversEveryCommandAndFlag checks docs/reference/cli.md
// against the command tree, in both directions.
//
// Forward: every command, except help and hidden ones, has a heading whose
// text starts with `wayfindr <path>` in backticks, and every local flag of the
// command (not an inherited one, not hidden, not --help) appears as --name in
// that heading's section: the lines up to the next heading of the same or a
// higher level. The root's persistent flags must appear in the "Global flags"
// section. cobra's own completion command needs a heading, but its shell
// subcommands only if the page has headings for them.
//
// Reverse: every heading that starts with `wayfindr <words>` in backticks
// names a real command.
func TestDocsCLIReferenceCoversEveryCommandAndFlag(t *testing.T) {
	root := docsRoot(t)

	var headings []docsmd.Heading

	for _, h := range docsmd.Headings(t) {
		if h.File == cliReferencePage {
			headings = append(headings, h)
		}
	}

	byCommand := make(map[string]docsmd.Heading)

	for _, h := range headings {
		if path, ok := headingCommand(h.Text); ok {
			byCommand[path] = h
		}
	}

	commands := make(map[string]bool)

	walkCommands(root, func(c *cobra.Command) {
		path := strings.TrimPrefix(c.CommandPath(), root.Name()+" ")
		commands[path] = true

		if c == root || c.Hidden || c.Name() == "help" {
			return
		}

		h, ok := byCommand[path]

		if !ok {
			if c.Parent().Name() == "completion" {
				return
			}

			t.Errorf("%s has no heading starting with `wayfindr %s`", cliReferencePage, path)

			return
		}

		section := docsmd.Section(t, h)

		eachFlag(c.LocalFlags(), func(f *pflag.Flag) {
			if mentionsFlag(section, f.Name) {
				return
			}

			// A flag the section hands to another command's table is checked there.
			if other, ok := sharedFlagTable[path]; ok && flagCoveredBy(t, root, byCommand, other, f.Name) {
				return
			}

			t.Errorf("%s:%d: the section of `wayfindr %s` does not mention --%s", h.File, h.Line, path, f.Name)
		})
	})

	for _, h := range headings {
		if h.Text == "Global flags" {
			section := docsmd.Section(t, h)

			eachFlag(root.PersistentFlags(), func(f *pflag.Flag) {
				if !mentionsFlag(section, f.Name) {
					t.Errorf("%s:%d: the Global flags section does not mention --%s", h.File, h.Line, f.Name)
				}
			})

			continue
		}

		if path, ok := headingCommand(h.Text); ok && !commands[path] {
			t.Errorf("%s:%d: heading names `wayfindr %s`, which is not a command", h.File, h.Line, path)
		}
	}

	if _, ok := byCommand["init"]; !ok {
		t.Fatalf("%s has no `wayfindr init` heading; is the page or the heading rule broken?", cliReferencePage)
	}
}

// sharedFlagTable names the commands whose section sends the reader to another
// command's flag table instead of repeating it: connector edit's section says
// "The flags are in the table under connector add". A flag of such a command
// that its own section does not mention must be a flag of the other command
// and appear in the other command's section.
var sharedFlagTable = map[string]string{"connector edit": "connector add"}

func flagCoveredBy(t *testing.T, root *cobra.Command, byCommand map[string]docsmd.Heading, path, name string) bool {
	t.Helper()

	other, _, err := root.Find(strings.Fields(path))

	if err != nil || other.LocalFlags().Lookup(name) == nil {
		return false
	}

	h, ok := byCommand[path]

	return ok && mentionsFlag(docsmd.Section(t, h), name)
}

var headingCommandRE = regexp.MustCompile("^`wayfindr ([^`]*)`")

// headingCommand returns the command path a heading names: its text starts
// with `wayfindr <words>` in backticks. Words that are arguments, <id> or
// [tool], or flags are not part of the path.
func headingCommand(text string) (string, bool) {
	m := headingCommandRE.FindStringSubmatch(text)

	if m == nil {
		return "", false
	}

	var path []string

	for _, w := range strings.Fields(m[1]) {
		if strings.ContainsAny(w[:1], "<[-") {
			break
		}

		path = append(path, w)
	}

	return strings.Join(path, " "), len(path) > 0
}

func walkCommands(c *cobra.Command, fn func(*cobra.Command)) {
	fn(c)

	for _, sub := range c.Commands() {
		walkCommands(sub, fn)
	}
}

// eachFlag calls fn for each flag of fs a person can use: not hidden, and not
// the --help cobra adds.
func eachFlag(fs *pflag.FlagSet, fn func(*pflag.Flag)) {
	fs.VisitAll(func(f *pflag.Flag) {
		if !f.Hidden && f.Name != "help" {
			fn(f)
		}
	})
}

// mentionsFlag reports whether text names --name as a whole flag, not as the
// start of a longer one such as --name-file.
func mentionsFlag(text, name string) bool {
	return regexp.MustCompile(`--` + regexp.QuoteMeta(name) + `($|[^A-Za-z0-9_-])`).MatchString(text)
}
