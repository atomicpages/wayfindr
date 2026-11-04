// Package redact keeps secrets that ride inside URLs out of errors, logs, and
// stored text (design §9: URL query strings are never logged). It is a leaf:
// it imports only the standard library.
package redact

import (
	"net/url"
	"strings"
)

// Mask replaces each redacted part.
const Mask = "REDACTED"

// URL returns raw, a single URL, with its userinfo, query and fragment each
// replaced by Mask, so "https://u:p@h/p?key=v#f" becomes
// "https://REDACTED@h/p?REDACTED#REDACTED". Use it on a value known to be a
// URL, such as a configured endpoint; use URLQueries on free text. A value
// that does not parse is replaced by Mask whole, since where its secrets
// sit is unknown.
func URL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return Mask
	}
	if u.User != nil {
		u.User = url.User(Mask)
	}
	if u.RawQuery != "" || u.ForceQuery {
		u.RawQuery, u.ForceQuery = Mask, false
	}
	if u.Fragment != "" {
		u.Fragment, u.RawFragment = Mask, ""
	}
	return u.String()
}

// URLQueries returns s with the query and fragment of every URL in it
// replaced by Mask, so "https://h/p?key=v#f" becomes
// "https://h/p?REDACTED#REDACTED". Use it on free text, such as a wrapped
// error, that may quote a URL; the rest of the text is unchanged.
//
// A URL is a scheme followed by "://", and runs until whitespace, a quote,
// an angle bracket, or a backtick. A backslash escape (as in a %q-quoted URL)
// stays inside it, so an escaped quote in a query does not end the
// redaction early. A URL without a scheme is not recognized.
func URLQueries(s string) string {
	if !strings.Contains(s, "://") {
		return s
	}
	var b strings.Builder
	rest := s
	for {
		sep := strings.Index(rest, "://")
		if sep < 0 {
			break
		}
		start := schemeStart(rest, sep)
		end := urlEnd(rest, sep+len("://"))
		if start == sep {
			// No scheme: not a URL. Copy past the separator and look again.
			b.WriteString(rest[:end])
			rest = rest[end:]
			continue
		}
		b.WriteString(rest[:start])
		b.WriteString(maskTail(rest[start:end]))
		rest = rest[end:]
	}
	b.WriteString(rest)
	return b.String()
}

// schemeStart returns where the scheme ending at s[sep] begins, or sep if
// there is none. A scheme is a letter followed by letters, digits, '+', '-',
// or '.' (RFC 3986 §3.1).
func schemeStart(s string, sep int) int {
	i := sep
	for i > 0 && isSchemeChar(s[i-1]) {
		i--
	}
	for i < sep && !isLetter(s[i]) {
		i++
	}
	return i
}

// urlEnd returns the index just past the URL whose authority starts at
// s[from].
func urlEnd(s string, from int) int {
	i := from
	for i < len(s) {
		switch c := s[i]; {
		case c == '\\' && i+1 < len(s):
			i += 2
			continue
		case c <= ' ', c == '"', c == '\'', c == '<', c == '>', c == '`':
			return i
		}
		i++
	}
	return len(s)
}

// maskTail replaces the query and fragment of a single URL with Mask.
func maskTail(u string) string {
	cut := strings.IndexAny(u, "?#")
	if cut < 0 {
		return u
	}
	head, tail := u[:cut], u[cut:]
	if tail[0] == '#' {
		return head + "#" + Mask
	}
	if strings.Contains(tail, "#") {
		return head + "?" + Mask + "#" + Mask
	}
	return head + "?" + Mask
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func isSchemeChar(c byte) bool {
	return isLetter(c) || c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.'
}
