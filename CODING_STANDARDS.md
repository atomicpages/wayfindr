# Coding Standards

These rules apply to all Go code in this repo. `make lint` enforces formatting
and the linters in `.golangci.yml`. Reviewers check the rest by hand.

Architecture rules are in `docs/design.md` §2 (package map, one-way
dependencies). Use domain terms from `GLOSSARY.md` in names, log fields, and
test names.

## Go style

- Follow Effective Go and the Go Code Review Comments.
- Everything lives under `internal/`. There is no public Go API.
- Write doc comments for exported identifiers. Comment *why*, not *what*.
- Prefer the standard library. Add a dependency only if `docs/design.md` §1
  lists it or an ADR justifies it.

## Errors

- Wrap with `%w` and add context: `fmt.Errorf("open store %s: %w", path, err)`.
- Return typed or sentinel errors at package seams, where callers branch on
  them (for example `upstream`, `auth`, `gateway`), and match them with
  `errors.Is` or `errors.As`. Inside a package, plain wrapping is enough.
- Handle an error once: either return it or log it, never both.
- Don't panic on recoverable conditions.

## Context

- `ctx context.Context` is the first parameter of every function that does
  network I/O, blocks, or calls something that does.
- A small helper that does only local file I/O through the standard library,
  which cannot honour a `ctx`, may omit it (for example a function that
  creates one file with `os.OpenFile`). Its callers still take `ctx`.
- Never store a `ctx` in a struct.

## State

- No package-level mutable state. Dependencies go in through constructors.
  Read-only tables are functions or constants, not `var`s.
- These package-level `var`s are fine, because nothing assigns to them:
  sentinel errors (`var ErrNotFound = errors.New(…)`), `//go:embed` file
  systems, and compile-time interface checks (`var _ I = (*T)(nil)`).
- There are two exceptions, and each needs a comment:
  - build metadata set with `-ldflags -X`, such as `version` and `commit`
    in `internal/cli`;
  - library switches that can only be set globally (for example
    `cobra.EnableTraverseRunHooks`). Set them once, in `init()`.

## Logging

- Use zerolog only. `internal/cli` creates the logger (JSON on stderr, level
  from `--log-level`) and puts it in the command context. Code below the CLI
  receives a `zerolog.Logger` through its constructor. It never uses the
  global `log` package.
- Field names are `snake_case` and use glossary nouns: `connector`, `tool`,
  `client`, `user_id`, `protocol_version`, `state`, `duration_ms`. Log errors
  with `.Err(err)`.
- Messages are short, lowercase, static strings. Put variable data in fields,
  not in `Msgf`.
- **Redaction (design §9).** Never log header values, tokens, authorization
  codes, secret values, or URL query strings. Log URLs without the query, and
  log header names only.

## Tests

- Use the stdlib `testing` package, with `github.com/google/go-cmp/cmp` for
  structural comparison. No testify.
- Test at agreed seams (the package's public interface), never internals.
  Expected values come from the spec or from literals, never from recomputing
  them the way the code does.
- Exception: an unexported pure function that encodes a decision table from
  the design (input in, decision out, no state or I/O) is its own seam. Test
  it directly with a table when that table is the clearest readable spec of
  the rules, for example `foldPlural` and `tokenize` in
  `internal/store/sqlite` (design §7.5). Say so in a comment on the test, and
  still cover the rules' effect at the package's public interface.
- Use table-driven tests with `t.Run` when cases share a shape.
- Use the fakes in `internal/testutil` (`fakeupstream`, `fakeas`) rather than
  hand-rolled mocks of internal collaborators.
- Tests must pass under `make race`.

## Commits

- One bead per commit:
  `<type>(<pkg>): <summary> (wayfindr-xxx)`, where type is `feat`, `fix`,
  `refactor`, `test`, `docs`, `chore`, or `build`.
