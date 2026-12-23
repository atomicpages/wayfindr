package cli

import (
	"fmt"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/atomicpages/wayfindr/internal/testutil/docsmd"
)

// docsRoot builds the command tree the docs describe: the root's commands
// plus cobra's default completion command. The help command is left out.
func docsRoot(t *testing.T) *cobra.Command {
	t.Helper()

	host, _ := testHost(t)
	root := newRootCmd(host)
	root.InitDefaultCompletionCmd()

	return root
}

// TestDocsShellExamplesNameRealCommandsAndFlags checks every `wayfindr …` line
// in the docs' sh, bash, and powershell blocks against the command tree: the
// first word after wayfindr (and its global flags) must be a command, and
// every flag after the command path must be a flag of the command it names,
// local or inherited. It reads flags only; arguments and flag values are not
// checked, and a bare `--` ends the check for that line.
func TestDocsShellExamplesNameRealCommandsAndFlags(t *testing.T) {
	root := docsRoot(t)
	checked := 0

	for _, b := range docsmd.Blocks(t) {
		if b.Lang != "sh" && b.Lang != "bash" && b.Lang != "powershell" {
			continue
		}

		for _, c := range shellCommands(b) {
			checked++

			t.Run(fmt.Sprintf("%s:%d", b.File, c.line), func(t *testing.T) {
				if err := checkShellCommand(root, c.words); err != nil {
					t.Errorf("%s:%d: %v (in %q)", b.File, c.line, err, c.text)
				}
			})
		}
	}

	if checked == 0 {
		t.Fatal("no wayfindr commands found in docs shell blocks; is the walk broken?")
	}
}

type shellCommand struct {
	line  int      // 1-based line in the page where the command starts
	text  string   // the command as written, for messages
	words []string // the words after `wayfindr`
}

// shellCommands returns the `wayfindr …` commands of a shell block. A line
// ending in \ (or a backtick, in powershell) continues on the next one.
func shellCommands(b docsmd.Block) []shellCommand {
	var cmds []shellCommand

	lines := strings.Split(strings.TrimSuffix(b.Body, "\n"), "\n")

	for i := 0; i < len(lines); i++ {
		start := i
		text := strings.TrimSpace(lines[i])

		for continues(text) && i+1 < len(lines) {
			i++
			text = strings.TrimSuffix(text, text[len(text)-1:]) + " " + strings.TrimSpace(lines[i])
		}

		text = strings.TrimPrefix(text, "$ ")

		if !strings.HasPrefix(text, "wayfindr ") {
			continue
		}

		words := shellWords(strings.TrimPrefix(text, "wayfindr "))
		// +1 for the fence line, +1 to be 1-based.
		cmds = append(cmds, shellCommand{line: b.Line + start + 1, text: text, words: words})
	}

	return cmds
}

func continues(s string) bool {
	return strings.HasSuffix(s, `\`) || strings.HasSuffix(s, "`")
}

// shellWords splits s into words the way a shell would for these examples:
// single and double quotes group, and the first unquoted |, &, ;, <, >, or
// word starting with # ends the command.
func shellWords(s string) []string {
	var (
		words []string
		cur   strings.Builder
		quote rune
		have  bool
	)

	flush := func() {
		if have {
			words = append(words, cur.String())
		}

		cur.Reset()

		have = false
	}

	for i, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0

				continue
			}

			cur.WriteRune(r)
		case r == '\'' || r == '"':
			quote, have = r, true
		case r == ' ' || r == '\t':
			flush()
		case strings.ContainsRune("|&;<>", r):
			flush()

			return words
		case r == '#' && !have && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t'):
			return words
		default:
			cur.WriteRune(r)

			have = true
		}
	}

	flush()

	return words
}

// takesValue reports whether flag word takes its value as the next word, as
// --since does in `--since 7d`: it names a flag of cmd that has no value of
// its own when it stands alone, as a bool has, and carries none, as
// `--since=7d` does. Only long flags and a lone short one are read: the
// CLI has no short flags.
func takesValue(cmd *cobra.Command, word string) bool {
	name := strings.TrimLeft(word, "-")

	if i := strings.IndexByte(name, '='); i >= 0 {
		return false
	}

	find := func(fs *pflag.FlagSet) *pflag.Flag { return fs.Lookup(name) }

	if !strings.HasPrefix(word, "--") {
		if len(name) != 1 {
			return false
		}

		find = func(fs *pflag.FlagSet) *pflag.Flag { return fs.ShorthandLookup(name) }
	}

	f := find(cmd.LocalFlags())

	if f == nil {
		f = find(cmd.InheritedFlags())
	}

	return f != nil && f.NoOptDefVal == ""
}

// checkShellCommand resolves words, the arguments after `wayfindr`, against
// root.
func checkShellCommand(root *cobra.Command, words []string) error {
	cmd := root
	first := true
	// descending stays true until the first positional argument: after it,
	// a word that names a subcommand is an argument, not a command.
	descending := true

	var flags []string

	for i := 0; i < len(words); i++ {
		w := words[i]

		switch {
		case w == "--":
			i = len(words)
		case strings.HasPrefix(w, "-") && len(w) > 1:
			flags = append(flags, w)

			// The value of a flag that takes one is neither a command nor
			// an argument: `wayfindr calls --since 7d` asks nothing of 7d.
			if takesValue(cmd, w) {
				i++
			}
		case first:
			first = false
			next := findSubcommand(cmd, w)

			if next == nil {
				return fmt.Errorf("%q is not a wayfindr command", w)
			}

			cmd = next
		case descending && cmd.HasSubCommands():
			next := findSubcommand(cmd, w)

			if next != nil {
				cmd = next

				continue
			}

			// Every group, such as `wayfindr connector`, runs runGroup,
			// which refuses any word that is not one of its subcommands.
			return fmt.Errorf("%q is not a subcommand of '%s'", w, cmd.CommandPath())
		default:
			descending = false
		}
	}

	for _, f := range flags {
		if err := checkFlag(cmd, f); err != nil {
			return err
		}
	}

	return nil
}

func findSubcommand(cmd *cobra.Command, name string) *cobra.Command {
	for _, c := range cmd.Commands() {
		if c.Name() == name || c.HasAlias(name) {
			return c
		}
	}

	return nil
}

// checkFlag checks one flag word, such as --since, --since=7d, or -n, against
// cmd's local and inherited flags. --help and -h always exist: cobra adds them
// when it runs a command.
func checkFlag(cmd *cobra.Command, word string) error {
	name := strings.TrimLeft(word, "-")

	if i := strings.IndexByte(name, '='); i >= 0 {
		name = name[:i]
	}

	if name == "help" || (name == "h" && !strings.HasPrefix(word, "--")) {
		return nil
	}

	lookup := func(fs *pflag.FlagSet) bool {
		if strings.HasPrefix(word, "--") {
			return fs.Lookup(name) != nil
		}

		// A short flag: -n. A cluster such as -nf is checked letter by letter.
		for _, r := range name {
			if fs.ShorthandLookup(string(r)) == nil {
				return false
			}
		}

		return true
	}

	if lookup(cmd.LocalFlags()) || lookup(cmd.InheritedFlags()) {
		return nil
	}

	return fmt.Errorf("%q is not a flag of `%s`", word, cmd.CommandPath())
}

// checkShellCommand is the rule the docs' shell examples are held to, a
// decision table tested directly (CODING_STANDARDS.md, Tests);
// TestDocsShellExamplesNameRealCommandsAndFlags runs it over the docs. A
// flag's value is neither a command nor an argument, on whichever command
// the flag is: `calls` lists, with flags of its own, and has subcommands.
func TestCheckShellCommandSkipsTheValuesOfFlagsThatTakeThem(t *testing.T) {
	root := docsRoot(t)

	for _, tt := range []struct {
		// words come after `wayfindr`.
		words []string
		// want is the error, or "" for a command the tree accepts.
		want string
	}{
		{[]string{"calls", "--since", "7d", "--errors"}, ""},
		{[]string{"calls", "--since", "48h", "--limit", "1000"}, ""},
		{[]string{"calls", "--connector", "github", "--connector", "linear", "--json"}, ""},
		{[]string{"calls", "--token", "nightly-triage", "--tool", "linear.create_issue", "--class", "write", "--chain", "chain-8", "--repeats"}, ""},
		{[]string{"calls", "--since=7d"}, ""},
		{[]string{"calls", "list", "--limit", "10"}, ""},
		{[]string{"calls", "ls", "--since", "7d"}, ""},
		{[]string{"calls", "show", "0193f0c5-6b2e-7000-8000-000000000008"}, ""},
		{[]string{"calls", "show", "--json", "0193f0c5-6b2e-7000-8000-000000000008"}, ""},
		// A global flag takes its value wherever it stands.
		{[]string{"--log-level", "debug", "status"}, ""},
		{[]string{"status", "--log-level", "debug"}, ""},
		{[]string{"connector", "--config", "/tmp/wayfindr.toml", "list"}, ""},
		// A bare word is refused by a command that has subcommands: after a
		// bool, which takes no value, and after an unknown flag, which the
		// checker can't know takes one.
		{[]string{"calls", "--errors", "7d"}, `"7d" is not a subcommand of 'wayfindr calls'`},
		{[]string{"calls", "--json", "7d"}, `"7d" is not a subcommand of 'wayfindr calls'`},
		{[]string{"calls", "7d"}, `"7d" is not a subcommand of 'wayfindr calls'`},
		{[]string{"calls", "--nope", "7d", "show"}, `"7d" is not a subcommand of 'wayfindr calls'`},
		{[]string{"approvals", "7d"}, `"7d" is not a subcommand of 'wayfindr approvals'`},
		{[]string{"connector", "nope"}, `"nope" is not a subcommand of 'wayfindr connector'`},
		// A listing's flag is not its subcommand's.
		{[]string{"calls", "--since", "7d", "show", "abc"}, `"--since" is not a flag of ` + "`wayfindr calls show`"},
	} {
		t.Run(strings.Join(tt.words, " "), func(t *testing.T) {
			got := ""

			if err := checkShellCommand(root, tt.words); err != nil {
				got = err.Error()
			}

			if got != tt.want {
				t.Errorf("checkShellCommand(%q) = %q, want %q", tt.words, got, tt.want)
			}
		})
	}
}
