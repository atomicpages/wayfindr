package config

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Template is a config string that may contain ${env:NAME} and
// ${secret:name} references (design §4). It holds the text exactly as
// written; Load checks its syntax but never resolves it, so a changed
// environment variable or `wayfindr secret set` takes effect on the next
// Resolve without a reload.
//
// A "$" not followed by "{" is literal. There is no escape for a literal
// "${".
type Template string

// RefKind is the source a reference reads from.
type RefKind string

// Reference kinds.
const (
	RefEnv    RefKind = "env"
	RefSecret RefKind = "secret"
)

// Ref is one ${kind:name} reference inside a Template.
type Ref struct {
	Kind RefKind
	Name string
}

// String renders the reference as it is written in config, e.g.
// "${secret:slack_client_secret}". It never contains the value.
func (r Ref) String() string { return "${" + string(r.Kind) + ":" + r.Name + "}" }

// Resolver supplies the value of a reference. Implementations return an
// error wrapping ErrNotFound when the variable or secret does not exist.
type Resolver interface {
	Resolve(ctx context.Context, ref Ref) (string, error)
}

// ResolverFunc adapts a function to Resolver.
type ResolverFunc func(ctx context.Context, ref Ref) (string, error)

// Resolve calls f.
func (f ResolverFunc) Resolve(ctx context.Context, ref Ref) (string, error) { return f(ctx, ref) }

// ErrNotFound is what a Resolver wraps when a referenced environment
// variable or secret does not exist.
var ErrNotFound = errors.New("reference not found")

// ResolveError reports which reference could not be resolved, so the caller
// can name it in the connector's auth_error reason (design §4).
type ResolveError struct {
	Ref Ref
	Err error
}

func (e *ResolveError) Error() string { return fmt.Sprintf("resolve %s: %v", e.Ref, e.Err) }

// Unwrap returns the resolver's error.
func (e *ResolveError) Unwrap() error { return e.Err }

// TemplateError is a syntax error in a Template.
type TemplateError struct {
	// Offset is the byte offset of the offending "${".
	Offset int
	Reason string
}

func (e *TemplateError) Error() string {
	return fmt.Sprintf("bad reference at offset %d: %s", e.Offset, e.Reason)
}

// Refs returns the references in t, in order. It fails with a
// *TemplateError if t is malformed.
func (t Template) Refs() ([]Ref, error) {
	segs, err := t.parse()
	if err != nil {
		return nil, err
	}
	var refs []Ref
	for _, sg := range segs {
		if sg.isRef {
			refs = append(refs, sg.ref)
		}
	}
	return refs, nil
}

// Resolve returns t with every reference replaced by its value from r.
// Values are inserted verbatim and are not themselves expanded. A malformed
// template fails with a *TemplateError before r is called; a resolver
// failure is returned as a *ResolveError naming the reference.
func (t Template) Resolve(ctx context.Context, r Resolver) (string, error) {
	segs, err := t.parse()
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, sg := range segs {
		if !sg.isRef {
			b.WriteString(sg.lit)
			continue
		}
		v, err := r.Resolve(ctx, sg.ref)
		if err != nil {
			return "", &ResolveError{Ref: sg.ref, Err: err}
		}
		b.WriteString(v)
	}
	return b.String(), nil
}

// segment is either literal text or one reference.
type segment struct {
	lit   string
	ref   Ref
	isRef bool
}

func (t Template) parse() ([]segment, error) {
	var segs []segment
	s := string(t)
	base := 0
	for {
		i := strings.Index(s, "${")
		if i < 0 {
			if s != "" {
				segs = append(segs, segment{lit: s})
			}
			return segs, nil
		}
		if i > 0 {
			segs = append(segs, segment{lit: s[:i]})
		}
		off := base + i
		end := strings.IndexByte(s[i:], '}')
		if end < 0 {
			return nil, &TemplateError{Offset: off, Reason: "missing closing \"}\""}
		}
		r, err := parseRef(s[i+2 : i+end])
		if err != nil {
			return nil, &TemplateError{Offset: off, Reason: err.Error()}
		}
		segs = append(segs, segment{ref: r, isRef: true})
		s = s[i+end+1:]
		base = off + end + 1
	}
}

func parseRef(body string) (Ref, error) {
	kind, name, ok := strings.Cut(body, ":")
	if !ok {
		return Ref{}, fmt.Errorf("%q is not ${env:NAME} or ${secret:name}", "${"+body+"}")
	}
	switch RefKind(kind) {
	case RefEnv:
		if !isEnvName(name) {
			return Ref{}, fmt.Errorf("env name %q must match [A-Za-z_][A-Za-z0-9_]*", name)
		}
	case RefSecret:
		if !ValidSecretName(name) {
			return Ref{}, fmt.Errorf("secret name %q must match %s", name, SecretNameGrammar)
		}
	default:
		return Ref{}, fmt.Errorf("unknown reference kind %q (want env or secret)", kind)
	}
	return Ref{Kind: RefKind(kind), Name: name}, nil
}

func isEnvName(s string) bool {
	if s == "" {
		return false
	}
	for i, c := range s {
		switch {
		case c == '_', c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z':
		case c >= '0' && c <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}

// SecretNameGrammar is the grammar of a ${secret:name} name (design §4),
// for error messages.
const SecretNameGrammar = "[A-Za-z0-9][A-Za-z0-9_.-]*" //nolint:gosec // G101: a grammar, not a credential

// ValidSecretName reports whether s matches SecretNameGrammar. Setting a
// secret checks it too, so no stored secret has a name no reference can
// name.
func ValidSecretName(s string) bool {
	if s == "" {
		return false
	}
	for i, c := range s {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case (c == '_' || c == '.' || c == '-') && i > 0:
		default:
			return false
		}
	}
	return true
}
