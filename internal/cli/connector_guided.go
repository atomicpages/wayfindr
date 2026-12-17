package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/atomicpages/wayfindr/internal/config"
)

// errNoAnswerAdded ends a guided `connector add` whose input ended before
// the last question: nothing was written, stored, or asked of a server.
var errNoAnswerAdded = errors.New("the input ended before the last answer, so nothing was added")

// guidedConnector is what a guided `connector add` asks for: the name,
// command, and flags the command line would otherwise give.
type guidedConnector struct {
	name    string
	command []string
	flags   connectorFlags
}

// guidedTerminal returns the terminal to ask on when `connector add` should
// ask for the connector instead of reading it from the command line: stdin
// is a terminal, at most the name is given, there is no command after --,
// and no flag of the command but --no-wait is set. Anything else is the
// command line's to say, so its errors are unchanged.
func guidedTerminal(cmd *cobra.Command, args []string) (*os.File, bool) {
	if cmd.ArgsLenAtDash() >= 0 || len(args) > 1 {
		return nil, false
	}

	other := false

	// LocalFlags is a new set over the same flags: Visit would see none set
	// in it, so read each flag's own Changed.
	cmd.LocalFlags().VisitAll(func(fl *pflag.Flag) {
		if fl.Changed && fl.Name != "no-wait" {
			other = true
		}
	})

	if other {
		return nil, false
	}

	return terminal(cmd.InOrStdin())
}

// connectorNameCheck returns the check a guided add puts the name through
// before it asks anything else, so a bad or taken name is not found only
// after every answer: the name must be valid and not in the config file
// yet. runConnectorAdd still checks the file again when it writes.
func connectorNameCheck(host Host) (func(string) error, error) {
	p, src, err := readConfigFile(host)

	if err != nil {
		return nil, err
	}

	cfg, err := config.Parse(src, configOptions(host, p))

	if err != nil {
		return nil, editError(&config.Error{Kind: config.KindUnsafe, Case: config.CaseUnparsable, Err: err})
	}

	return func(name string) error {
		if !config.IsConnectorName(name) {
			return fmt.Errorf("a connector name must match %s", config.NameGrammar)
		}

		if _, ok := cfg.Connectors[name]; ok {
			return editError(&config.Error{Kind: config.KindConflict, Case: config.CaseConnectorExists, Connector: name})
		}

		return nil
	}, nil
}

// askConnector asks on in and out for what name, if empty, and the rest of
// the connector would be, shows the command line that adds it, and asks to
// go on. add is false when the user said no. checkName refuses a given name
// and asks again for a typed one. The secret values are not asked here:
// runConnectorAdd asks for them, without echo, as it does for
// --secret-header and --secret-env.
func askConnector(in *os.File, out io.Writer, name string, noWait bool, checkName func(string) error) (g guidedConnector, add bool, err error) {
	q := asker{in: in, out: out}
	g = guidedConnector{name: name, flags: connectorFlags{noWait: noWait}}

	if g.name != "" {
		if err := checkName(g.name); err != nil {
			return g, false, err
		}
	} else if g.name, err = q.checked("Connector name: ", checkName); err != nil {
		return g, false, err
	}

	target, err := q.required("Server URL, or the command that starts it: ")

	if err != nil {
		return g, false, err
	}

	if isHTTPURL(target) {
		g.flags.url = target

		if err := askSignIn(q, &g.flags); err != nil {
			return g, false, err
		}
	} else {
		g.command = strings.Fields(target)
		names, err := q.checked("Secret environment variables (names, space separated; empty for none): ", envNames)

		if err != nil {
			return g, false, err
		}

		g.flags.secretEnv = strings.Fields(names)
	}

	if err := writeReview(out, g); err != nil {
		return g, false, err
	}

	add, err = q.yesNo("Add it? [Y/n] ", true)

	if err != nil || add {
		return g, add, err
	}

	_, err = fmt.Fprintln(out, "Nothing changed.")

	return g, false, err
}

// isHTTPURL reports whether s is a URL rather than a command: it starts
// with http:// or https://, in any case.
func isHTTPURL(s string) bool {
	l := strings.ToLower(s)

	return strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://")
}

// askSignIn asks how an HTTP connector signs in, with the console's
// choices, and sets the flags that choice stands for.
func askSignIn(q asker, f *connectorFlags) error {
	const menu = "How does it sign in?\n" +
		"  1) find out from the server (default)\n" +
		"  2) OAuth\n" +
		"  3) an API key in a header\n" +
		"  4) no sign-in\n"

	if _, err := fmt.Fprint(q.out, menu); err != nil {
		return err
	}

	for {
		choice, err := q.line("Choose [1]: ")

		if err != nil {
			return err
		}

		switch choice {
		case "", "1":
			return nil
		case "2":
			return askOAuthClient(q, f)
		case "3":
			header, err := q.checked("Header name [Authorization]: ", headerName)

			if err != nil {
				return err
			}

			if header == "" {
				header = "Authorization"
			}

			f.secretHeaders = []string{header}
			_, err = fmt.Fprintln(q.out, "You type its value after the review, without echo; for Authorization, the whole value, such as Bearer <key>.")

			return err
		case "4":
			f.noOAuth = true

			return nil
		}

		if _, err := fmt.Fprintln(q.out, "  Answer 1, 2, 3, or 4."); err != nil {
			return err
		}
	}
}

// askOAuthClient asks for an OAuth connector's pre-registered client, if
// any, and its scopes.
func askOAuthClient(q asker, f *connectorFlags) error {
	f.oauth = true
	id, err := q.line("OAuth client ID (empty to register automatically): ")

	if err != nil {
		return err
	}

	if id != "" {
		f.clientID = id

		if f.clientSecret, err = q.yesNo("Does it have a client secret? [y/N] ", false); err != nil {
			return err
		}
	}

	// Split as the console's form splits them.
	scopes, err := q.line("Scopes (space or comma separated; empty for none): ")
	f.scopes = strings.FieldsFunc(scopes, func(r rune) bool { return r == ',' || r == ' ' })

	return err
}

// envNames refuses an answer naming a variable with "=" in it, such as
// API_KEY=abc: only names are asked here, and the values come later.
func envNames(answer string) error {
	if strings.Contains(answer, "=") {
		return errors.New("give the names only, such as API_KEY; their values are asked after the review")
	}

	return nil
}

// headerName refuses a header name that is not an HTTP token (RFC 9110
// §5.1), such as "x-api-key:" or one with a space. Empty is the default.
func headerName(answer string) error {
	for _, r := range answer {
		if !isTokenChar(r) {
			return errors.New("give the header's name alone, such as x-api-key, with no colon or space")
		}
	}

	return nil
}

// isTokenChar reports whether r is a tchar of RFC 9110 §5.6.2.
func isTokenChar(r rune) bool {
	switch {
	case r >= '0' && r <= '9', r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
		return true
	}

	return strings.ContainsRune("!#$%&'*+-.^_`|~", r)
}

// writeReview shows the command line that adds g, so the user sees what
// will be written and learns the flags, and for a command, each argument
// exactly as the server will get it.
func writeReview(out io.Writer, g guidedConnector) error {
	var b strings.Builder
	fmt.Fprintf(&b, "\nThis runs:\n  %s\n", g.commandLine())

	if len(g.command) > 0 {
		fmt.Fprintf(&b, "Wayfindr will run %s", g.command[0])

		if len(g.command) > 1 {
			b.WriteString(" with these arguments:")
		}

		b.WriteString("\n")

		for _, a := range g.command[1:] {
			fmt.Fprintf(&b, "  %s\n", a)
		}

		// The config expands a leading ~ and, in arguments, ${env:…} and
		// ${secret:…} itself (design §4); shell syntax it does not read is
		// passed on as typed.
		bare := strings.NewReplacer("${env:", "", "${secret:", "").Replace(strings.Join(g.command, " "))

		if strings.ContainsAny(bare, "$'\"\\`") {
			b.WriteString("No shell reads them: $VAR, quotes, and backslashes stay as typed; in an argument, write ${env:NAME} for a variable.\n" +
				"For an argument with spaces, answer n and give the command after --.\n")
		}
	}

	_, err := io.WriteString(out, b.String())

	return err
}

// commandLine is the `wayfindr connector add` command that gives g's flags.
func (g guidedConnector) commandLine() string {
	f := g.flags
	w := []string{"wayfindr", "connector", "add", shellWord(g.name)}
	flag := func(name string, values ...string) {
		for _, v := range values {
			w = append(w, "--"+name, shellWord(v))
		}
	}

	if f.url != "" {
		flag("url", f.url)
	}

	if f.oauth && !f.configuresOAuth() {
		w = append(w, "--oauth")
	}

	if f.noOAuth {
		w = append(w, "--no-oauth")
	}

	if f.clientID != "" {
		flag("client-id", f.clientID)
	}

	if f.clientSecret {
		w = append(w, "--client-secret")
	}

	flag("scope", f.scopes...)
	flag("secret-header", f.secretHeaders...)
	flag("secret-env", f.secretEnv...)

	if f.noWait {
		w = append(w, "--no-wait")
	}

	if len(g.command) > 0 {
		w = append(w, "--")

		for _, a := range g.command {
			w = append(w, shellWord(a))
		}
	}

	return strings.Join(w, " ")
}

// shellWord is s as a POSIX shell word: bare when it holds only characters
// no shell treats specially, else single-quoted.
func shellWord(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-./:@%+=,") == "" {
		return s
	}

	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// asker asks questions on a terminal, one line per answer.
type asker struct {
	in  *os.File
	out io.Writer
}

// line asks question and reads one line, trimmed. It reads a byte at a
// time: a buffered reader would keep input typed ahead for the secret
// prompts that read the same terminal after it.
func (a asker) line(question string) (string, error) {
	if _, err := fmt.Fprint(a.out, question); err != nil {
		return "", err
	}

	var line []byte
	one := make([]byte, 1)

	for {
		n, err := a.in.Read(one)

		if n == 1 {
			if one[0] == '\n' {
				return strings.TrimSpace(string(line)), nil
			}

			line = append(line, one[0])

			continue
		}

		if errors.Is(err, io.EOF) {
			return "", errNoAnswerAdded
		}

		if err != nil {
			return "", fmt.Errorf("read an answer: %w", err)
		}
	}
}

// required asks question until the answer is not empty.
func (a asker) required(question string) (string, error) {
	return a.checked(question, func(v string) error {
		if v == "" {
			return errAskAgain
		}

		return nil
	})
}

// errAskAgain makes checked ask again without saying why: the question
// says it.
var errAskAgain = errors.New("ask again")

// checked asks question until check accepts the answer, saying why it
// refused each one.
func (a asker) checked(question string, check func(string) error) (string, error) {
	for {
		v, err := a.line(question)

		if err != nil {
			return "", err
		}

		err = check(v)

		if err == nil {
			return v, nil
		}

		if errors.Is(err, errAskAgain) {
			continue
		}

		if _, err := fmt.Fprintln(a.out, "  "+err.Error()); err != nil {
			return "", err
		}
	}
}

// yesNo asks a yes-or-no question until the answer is y, yes, n, or no, in
// any case; an empty answer is def. A typo is asked again, not taken as no
// after a full set of answers.
func (a asker) yesNo(question string, def bool) (bool, error) {
	v, err := a.checked(question, func(v string) error {
		switch strings.ToLower(v) {
		case "", "y", "yes", "n", "no":
			return nil
		}

		return errors.New("answer y or n")
	})

	if err != nil {
		return false, err
	}

	switch strings.ToLower(v) {
	case "":
		return def, nil
	case "y", "yes":
		return true, nil
	default:
		return false, nil
	}
}
