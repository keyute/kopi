# Kopi guidelines

Kopi is a terminal coding agent in Go, built on PiG. `docs/` says what it does for a user; this file holds rules that neither the code nor the docs show.

## Workflow

- Use Taskfile, never the Go tools directly: `task build`, `task test`, `task lint`, `task fmt`. For one test: `task test -- ./internal/foo -run TestX`.
- `task test` runs with `-race`; use `task test:norace` for allocation checks.
- Never commit, tag or push.
- A change to what a user sees updates its doc in the same change.

## Read before changing

| Changing | Read |
| --- | --- |
| `internal/tui` | `internal/tui/AGENTS.md` |
| `internal/pigruntime`, or use of PiG | `internal/pigruntime/AGENTS.md` |
| Permissions, the classifier | `docs/permissions.md` |
| The sandbox | `docs/sandbox.md` |
| A tool, modes, background tasks | `docs/tools.md` |
| Commands, keys, print mode | `docs/usage.md` |
| A config key | `docs/configuration.md` |
| Subagents, workflows | `docs/subagents.md`, `docs/workflows.md` |
| MCP, skills, trust, instruction files | `docs/mcp.md`, `docs/skills.md`, `docs/trust.md` |
| Models, sign-in, plan limits | `docs/providers.md` |

## Layout

- `cmd/` holds flags, wiring and command-line wording, one file per subcommand. Decisions live under `internal/<noun>`.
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
- A saved session supplies no setting. Every session opens with the config and its flags; what the human typed (`/model`, `/effort`, `/add-dir`) lasts until Kopi exits; what they granted a session (mode, edits, `Workflow`) ends with it.
- There is always a session, except during the first-run login.
- Trust answers and sign-ins are saved; `--trust` is not.

## Print mode

- Print mode is the same controller with no human. Tools, rules, config, the sandbox and model-facing text stay the same, except what needs a person or a terminal, or says when the run ends.
- It never waits for a person: a call that would ask is denied. Its prompt is sent as written, so nothing in it is a command or a grant.
- Only `fullscreen` in `cmd/root.go` and `Config.Unattended` in `internal/app` say which interface runs. A nil part, such as the plan store, never stands in for that.

## Configuration

- The binary owns how Kopi works; the user owns what differs between machines. Build in no paths, credentials, providers, models or personal rules.
- Add a key only for a setting someone needs to change, with its default in `config.Defaults()`. A flag over a key is a config layer, not a second code path. Limits are constants; only one sized to something outside Kopi becomes a key, when someone hits it.
- Use a format most agents share (`AGENTS.md`, `.agents/skills`, `.mcp.json`) as it is, and add no fields to it.
- When it is unclear whether something is built in or configured, follow most peer agents.

## Models

- Resolve the model and what it can do when they are used, never at start. An open subagent or workflow agent keeps the model and tools it opened with.
- A model key only picks a model and falls back to the session model. A separate key turns the feature on or off.
- Keep the effort that was asked for and clamp it to the model in use. Leave out an image it cannot read; fail naming the model when it cannot serve a call at all.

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
- Never use `//nolint`. A rule a linter can hold goes in `.golangci.yml`, not here.
- Tests use testify, hand-written fakes, `t.TempDir()` and no network or real credentials. They synchronise on channels; timing uses `synctest`, never a real sleep. Each test file pairs with its source; shared helpers go in `<pkg>test`.

## Docs

- README is a landing page. `docs/<topic>.md` says what a user does and sees; each fact is in one topic and others link to it.
- Use tables for flags, keys and limits. Describe a mechanism only where the user must act on it.
- A rule for one package goes in that package's `AGENTS.md`. Add one here only if it crosses packages and the code cannot show it.
