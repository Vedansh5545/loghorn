---
name: cli-design
description: Use when adding, renaming or removing a loghorn command or flag, writing or changing its help text, deciding what a command prints, or proposing a new command or option for a feature request.
---

# Designing loghorn commands

## Core principle

A person or an LLM should be able to predict what a command does from its
name and flags alone, before running it, and combine it with the other
commands without reading its output for clues. Every rule below serves
that. The decisions behind them, with the alternatives that lost, are
D-043 to D-048 in `docs/DECISIONS.md`; the rules about the code itself
(flag sets, help tests, the agent check) are in `CLAUDE.md`, "Commands
and serve".

## The rules

1. **The verb names the whole operation.** From the name alone a reader
   knows what happens to the data: is it stored, where, what can read it
   afterwards, and when does it go away. `import` passes; `open` failed (it
   stored nothing and said so nowhere). `diff` fails for "error messages new
   since an hour ago": it does not say what is compared.
2. **One way to say each thing.** A flag means the same on every command:
   `-app`, `-tests`, `-serve`, `-json`, `-limit`, `-timeout`. Every time value
   takes one syntax, the one the page's range uses: a relative `3d` or
   `1h30m` (`query.ParseAgo`) or RFC 3339 (`parseTime` in
   `internal/query/query.go`). Before adding a flag, look for the existing one.
   Never offer a positional form beside a flag, or two flags for one value.
3. **A flag adjusts the command; it never turns it into another one.** If a
   flag changes what the command is for or what it prints (`open -filter`
   printed records instead of loading them, and `-view` existed only to undo
   it), it is a separate command, or a composition with one that exists.
4. **Criteria the user can see and change.** A built-in notion of
   "important", "new" or "failed" hidden in Go is ambiguous and goes stale
   (`engine.IsImportant`, issue #25). Express it as a query over stored
   data: SQL, a favorite, the page. A command may ship a default query, but
   the user reads and edits it.
5. **Nothing keeps running unless asked.** `-serve` is the one flag that
   means "keep a server up until Ctrl-C". Without it a command finishes and
   exits. Any server a command starts listens on a socket, because clients
   find serve only through `$LOGHORN_SOCKET`; then `query`, `ui`, `here`
   and `status` reach it unchanged.
6. **Commands compose through `--` and the environment.** To run something
   against what a command set up, take `-- <cmd>` and set the variable the
   other command already reads (`import -temp f -- loghorn query …` sets
   `LOGHORN_SOCKET`). Never make the next step parse printed text.
7. **The same output for a person and an agent.** Never change format on
   detecting an agent, a pipe or a terminal. Machine-readable output is an
   opt-in `-json` (issue #31). Agent detection (`agent.go`) only protects
   the user's serve and data folder: it refuses what would start or install
   serve, and nothing else.
8. **stdout is data; stderr is talk.** Results and requested help go to
   stdout. URLs, progress, counts, warnings and hints go to stderr, so
   `| head`, `> file` and an agent all get just the answer.
9. **No prompts.** Anything a prompt would ask is a flag. A missing one is
   a usage error (exit 2) that names it: "nothing would read it; add
   `-- <cmd>` or `-serve`".
10. **Bounded by default.** Whatever fetches or scans has a default limit
    (`-limit`, `-timeout` 10s, `-gh-max-mb` 1024) and says on stderr when it
    stopped at one. An agent that forgets a flag gets a cut result, not
    gigabytes or a hang.
11. **Fail loudly; never lose data quietly.** serve down is an error, not a
    silent fallback (`run` without `-spool`). Records that must not be lost
    go through `AddWait`. A partial result says it is partial.
12. **Safe to run twice.** Agents retry. A repeat is harmless or skips what
    is already there (`import` skips GitHub jobs it has by job ID).
13. **Every message says what to do next.** "serve isn't running; start it
    with 'loghorn serve'". A stored import ends with how to query what it
    stored.
14. **Text from outside is cleaned before display.** Workflow names and log
    lines go through `ghjob.CleanText` / `CleanLog` (D-041): escape
    sequences and bidi marks fool a person and an LLM alike.
15. **No compatibility shims while loghorn has no users.** Rename or remove
    outright; no migration messages for old names. Revisit once it has
    users.

## Before proposing a command or flag

Answer each in one line in the proposal. A "no" or a "depends" is the
design problem to fix first.

| Question | Rule |
|---|---|
| Does the name say what happens to the data and how long it lives? | 1 |
| Is every value given one way, with an existing flag where one exists? | 2 |
| Does any flag change what the command is for? | 3 |
| Is every criterion (important, new, failed) a query the user can read? | 4 |
| Does anything stay running without `-serve`? Is it on a socket? | 5 |
| How does the next command use the result, without parsing text? | 6 |
| Is the output identical under an agent, a pipe and a terminal? | 7 |
| Does stdout carry only data? | 8 |
| What is the default bound, and what does it print when hit? | 10 |
| What happens when serve is down, and when it is run twice? | 11, 12 |

## Red flags in a draft

| You wrote | Instead |
|---|---|
| A flag and a positional argument for the same value | Keep the flag |
| A new time syntax (`2h..30m`, `-from-base A..B`) | One flag per time, parsed as the range is (`ParseAgo`, RFC 3339) |
| `-show`, `-filter`, `-to-sql`-style switches that change the output wholesale | A separate command, or `query` on the result |
| "Only on a terminal, also print…" / "under an agent, default to JSON" | One output; `-json` opt-in |
| A hidden normalization or importance rule | A query the user can see and edit |
| "Serves until Ctrl-C" with no `-serve` | Exit when done, or require `-serve` |
| A follow-up that copies an id out of the printed table | `-- <cmd>`, `-json`, or a query |

## Recording the decision

A change to the command set or a shared flag gets a D-entry in
`docs/DECISIONS.md` with its rejected alternatives and what would reopen
them. Later changes start from those reasons.
