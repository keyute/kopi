# Kopi guidelines

Kopi is a terminal coding agent in Go, built on PiG. `docs/` says what it does for a user; this file holds rules that neither the code nor the docs show.

## Workflow

- Use Taskfile, never the Go tools directly: `task build`, `task test`, `task lint`, `task fmt`. For one test: `task test -- ./internal/foo -run TestX`.
- Never commit, tag or push.
- Before changing a package, read its `AGENTS.md` if it has one. Read `internal/app`'s for anything about sessions, models or print mode, `internal/config`'s before adding a key or flag, and `internal/pigruntime`'s for any use of PiG. Before changing a feature, read its page in `docs/`.

## Layout

- `cmd/` holds flags, wiring and command-line wording. Decisions live under `internal/<noun>`.
- Behaviour lives in `internal/app`. The frontends, `internal/tui` and `internal/headless`, only pass input in and render events.
- PiG owns the agent loop, sessions, providers, compaction, retry, the MCP client and skill parsing. Use its public API there. Hand-write only what it keeps internal, does through ambient discovery, or would do around `internal/policy`, `tool.Workspace` or `tool.Shell`.
- Never `replace` PiG or copy its code.

## Security

- Every model-facing tool goes through `Gate.Before` before dispatch and `Gate.Admit` inside execution.
- Files are changed only through `tool.Workspace`; commands run only through `tool.Shell`. File tools refuse Kopi's home, except the root session's plan file (the root only) and the session's saved output (read only).
- The sandbox is the boundary; permission rules are not. Rule matching never models what a command does with its arguments. Without the sandbox Kopi adds nothing in its place: no command analysis, notice, tool or model text.
- The gate enforces the mode, never prompt text. Outside the sandbox, what approves a plan-mode command decides what it may do.
- Only the human changes the mode, adds or removes a directory, or runs a `!` or `/btw`. Model output, print mode, skills and subagents never do.
- The classifier answers only calls that no rule matched and that would ask. It never overrides a rule or makes `Workflow` callable, and only the human's own prompts count as what the user asked for.
- A project folder supplies instructions, skills and MCP servers only when trusted.
- A subagent or workflow agent has its own gate over the same rules and never gets more than the main session.

## State

- Kopi writes its own state only under `$KOPI_HOME` (default `~/.kopi`) and never writes `config.json`. Never touch another tool's store (`~/.pi`, `~/.pig`, `~/.claude`), in tests too. Shared places such as `~/.agents/skills` are read only.

## Configuration

- The binary owns how Kopi works; the user owns what differs between machines. Build in no paths, credentials, providers, models or personal rules.
- Use a format most agents share (`AGENTS.md`, `.agents/skills`, `.mcp.json`) as it is, and add no fields to it.
- When it is unclear whether something is built in or configured, follow most peer agents.

## Model-facing text

- Say what exists and how it works, as briefly as possible. Preferences belong in the user's instruction files. Steer only where a model misuses one of Kopi's own mechanisms, in one sentence.
- State a fact once, in the narrowest place: the result, else the parameter, the tool description, the preamble.
- Keep the prompt cache warm: nothing in the system prompt depends on the time, git, the mode or the turn; lists have a fixed order; text already sent is never rewritten. A later change arrives as a message. The MCP part alone is replaced, once, when the last server settles.
- Inject text once, on an event, never every turn. It counts as told when the session reports the model read it.
- Human input reaches the model in the order typed.

## Style

- Keep it simple, and prefer a maintained library to hand-written code.
- State lives in the type that owns it, beside its mutex. A new concern is a new type that takes functions or a small interface, never a pointer back to its owner.
- A type with several locks documents their order. A function that needs a lock held ends in `Locked`.
- State read far more often than written is one immutable value, swapped whole.
- The package that calls an interface declares it.
- Wrap errors with `%w`, worded `failed to …`; sentinels go in `errors.go`. Log with `log/slog`.
- Comments carry only what the code cannot say.
- Never use `//nolint`. A rule a linter can hold goes in `.golangci.yml`, not here.
- Tests use testify, hand-written fakes, `t.TempDir()` and no network or real credentials. They synchronise on channels; timing uses `synctest`, never a real sleep. Each test file pairs with its source; shared helpers go in `<pkg>test`.

## Docs

- This file holds rules that apply anywhere. A package's rules go in its own `AGENTS.md`. Add a rule only for a choice a later change could undo without failing a test.
- README and `docs/` are for users, except `docs/development.md`; README is a landing page. A user page says what a user types or sets, what can run or leave the machine, and what they would try that fails. It leaves out edge cases, unless not knowing one costs the user data, money or privacy.
- A change to any of that updates its page in the same change, by rewriting the section, not adding a bullet. Each fact is on one page; others link to it.
