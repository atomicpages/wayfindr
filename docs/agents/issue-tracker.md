# Issue tracker: beads (bd)

Issues and specs for this repo live in beads, a local Dolt database (`.beads/`). Use the `bd` CLI for every operation. Do not file GitHub issues for this repo's work; `atomicpages/wayfindr` on GitHub hosts code, not tickets. Run `bd prime` for the full command reference.

## Conventions

- **Create**: `bd create --title "..." --description "..." --type task|bug|feature|epic --priority 0-4`. For multi-line bodies use `--body-file -` with a heredoc. Add labels with `-l a,b`.
- **Read**: `bd show <id> --json --include-comments`.
- **List**: `bd list --status open --json`, filtered with `-l <label>` (AND), `--label-any`, `--parent <id>`, `--no-assignee`.
- **Sub-issue**: `bd create --parent <parent-id> ...`. List children with `bd children <parent-id>`.
- **Blocking**: `bd dep add <blocked> <blocker>` (or `bd create --deps blocked-by:<blocker>`). A ticket is unblocked when all its blockers are closed; `bd ready` lists only unblocked work.
- **Comment**: `bd comments add <id> "..."`.
- **Labels**: `bd label add <id> <label>` / `bd label remove <id> <label>` (or `bd update <id> --add-label ...`). Labels are free-form and need no pre-creation.
- **Close**: `bd close <id> --reason "..."`.
- **Never** use `bd edit` (it opens an interactive editor).

## When a skill says "publish to the issue tracker"

Create a bead with `bd create`. A spec becomes an `epic`; its tickets are children via `--parent`.

## When a skill says "fetch the relevant ticket"

`bd show <id> --json --include-comments`.

## Wayfinding operations

Used by `/wayfinder`. The **map** is an epic bead with child beads as tickets.

- **Map**: `bd create --type epic -l wayfinder:map --title "..." --body-file -` holding the Notes / Decisions-so-far / Fog body.
- **Child ticket**: `bd create --parent <map-id> -l wayfinder:<type>` where type is `research`/`prototype`/`grilling`/`task`.
- **Blocking**: see **Blocking** above.
- **Frontier query**: `bd ready --parent <map-id> --unassigned --json`; first in creation order wins.
- **Claim**: `bd update <id> --claim` as the session's first write.
- **Resolve**: `bd comments add <id> "<answer>"`, then `bd close <id> --reason "<gist>"`, then `bd update <map-id> --append-notes "<gist> — <id>"` to record it under Decisions-so-far.
