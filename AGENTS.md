# Kopi guidelines

## Workflow

- You must always use Taskfile to build, test, lint and format: `task build`, `task test`, `task lint`, `task fmt`. Tests run with `-race`; `task test:norace` runs them without it, for allocation checks the race detector distorts.
- Never commit, tag or push.
- Read a package's doc comment (`go doc ./internal/<pkg>`, its `doc.go`) before changing the package: it holds the rules that are that package's alone. A rule for one package is added there, not here.
- A sentence is added to this file only if it applies across packages, no linter or test can hold it, and it cannot be found by reading the code. A decision about one feature is not recorded here.
- README.md stays a landing page (install, quick start, doc links). `docs/<topic>.md` says what a user does and sees. A fact is in one topic and others link to it; what a user looks up (flags, keys, defaults, limits) is a table; a mechanism is described only where the user must act on it; a limitation is listed when a user can hit it.

## Layout

- Root `main.go` only calls `cmd.Execute()`.
- `cmd/` holds one file per cobra subcommand, each as `func xCmd() *cobra.Command`; a nested subcommand lives in its parent's file.
- `cmd/` holds flags, wiring and command-line wording; a decision, such as folder trust or the sandbox's policy, lives under `internal/`.
- Everything else lives under `internal/<noun>`.
- Behaviour lives in `internal/app`, the frontend-neutral controller. Frontends (`internal/tui`, `internal/headless`) only pass input in and render events.

## Interfaces

- Fullscreen and print mode are two frontends over one controller. They differ in one fact: fullscreen has a human at a terminal; print mode has none and is one run of the prompt it was started with. `fullscreen` in `cmd/root.go` and `Config.Unattended` in `internal/app` are that fact; no other code asks which interface runs.
- A part only one interface has (the plan store, the user's shell, prompt history) is nil in the other, and nil is tested only for that part's own use, never as a stand-in for the interface.
- A difference between them is one of four kinds; a new one is put in a kind when it is added:
  - An answer: what waits for a human (an approval, a question, a plan approval, a trust decision, a sign-in). Print mode never waits: the call is denied, a tool that only asks is not offered, an undecided folder stays untrusted, a missing credential fails the start. Only the classifier, where it already may, answers instead.
  - Control input: what a human types to Kopi, not to the model (commands, `!`, `/btw`, `ultracode`, `ultrathink`, mode switches) and its history. Print mode has none: its prompt is the caller's text, sent verbatim; nothing in it grants authority or changes a setting.
  - The screen: what only a terminal shows (the title, the status line and what is fetched only for it, drawn diagrams, where the log goes).
  - The run: fullscreen runs until the human leaves. A print run ends when its turn has ended and no agent it started (a subagent, a workflow) still runs. A background command is not waited for: its end starts no turn, and one still running at the end is stopped.
- Everything else is the same in both: the tools, the rules, the sandbox, subagents, workflows, MCP, and model-facing text except where it states one of the four. Nothing is withheld from print mode for being print mode, and no rule, key or flag means something else there.
- A print run runs only with Config. What a session is granted by typing has a Config form or print mode lacks it: mode (`mode`), edits (allow rules), directories (`--add-dir`), `Workflow` (an allow rule).

## PiG boundary

- PiG is Kopi's runtime: the agent loop, sessions and their files, providers and sign-in, compaction and retry, the MCP client and skill parsing are PiG's. Use PiG's public API for anything in that territory. Hand-write only what PiG keeps internal, what it does only through ambient discovery, or what would bypass `internal/policy`, `tool.Workspace` or `tool.Shell`.
- Model-written scripts run only through `pigruntime.RunScript`, over PiG's `codemode`.
- Never import PiG `internal/` packages, never add a `replace` for PiG, and never copy upstream code.

## Authority

- Every model-facing tool goes through `internal/policy`: `Gate.Before` in the pre-dispatch hook and `Gate.Admit` inside execution.
- File-modifying tools act only through `tool.Workspace` and the permission rules: confined to the workspace, with Kopi's home refused before any side effect. The only exceptions are the root session's plan file, for the root's `Read`, `Write` and `Edit`, and the session's saved output files, for `Read` and `Grep`.
- `Bash` runs commands only through `tool.Shell`: under the OS sandbox when it is enabled or available, unless the call sets `unsandboxed` and `sandbox.allowUnsandboxed` allows it.
- An unsandboxed call, and every call without the sandbox, follows the permission rules, the same in both modes: an allow rule or the opt-in classifier's approval of an unmatched call can allow it without a human, while explicit ask rules still ask.
- Plan mode never refuses `Bash`. A sandboxed call in plan mode runs under the sandbox's plan profile (workspace read-only), chosen from the mode `Gate.Admit` returns. Outside the sandbox, what a plan-mode command may do is decided by what approves it, never by text sent to the agent.
- The sandbox lets unmatched `Bash` run unasked by default; opt-in classifier review is separate. Without the sandbox Kopi adds nothing in its place: no command analysis, no notice, and no tool, tool description or preamble text offered only then. `Read`, `Grep`, `Glob` and `LS` are enough alone to explore the workspace and are the same with and without the sandbox.
- A `Bash(pattern)` allow rule vouches only for how the shell reads the command: plain words, every simple command matched. What a command or builtin does with its words (`git -c`, `find -exec`, `eval`, `read 'a[$(x)]'`) is the rule writer's: rule matching models no command's arguments, and no pattern is a boundary. The sandbox is.
- Only human control input changes mode: `/plan`, `/execute`, Shift+Tab and Yes in the `ExitPlanMode` dialog. Sessions start and resume in the configured `mode`.
- A command the human types with `!` is control input, not a tool call: it runs through `tool.Shell` outside the sandbox and the gate, only from the fullscreen composer and only for the main session. Model output, `Controller.Prompt`, print mode, skills and subagents never run one.
- `/btw` is control input under the same limits. Its question and answer never enter a session, and no tool call in the reply runs.
- The workspace is the start directory plus the directories the human adds; only human control input adds or removes one, and each is confined, ruled and sandboxed as the start directory is. An added directory is resolved once, into the spelling it was given in and its real path; the rules, the sandbox, trust and the model text take them from there.
- A folder supplies instruction files, skills and MCP servers only when it is trusted. `$KOPI_HOME/AGENTS.md` always loads.
- Skills load only from `$KOPI_HOME/skills`, `~/.agents/skills` and a trusted folder's `.agents/skills`. The `Skill` tool reads only inside the directory a loaded skill came from, and never Kopi's home outside `skills/`.
- MCP servers start only from `mcpServers` in `config.json` and from a trusted folder's `.mcp.json`. Every MCP tool call asks unless a rule allows it or the opt-in classifier reviews an unmatched call; deny rules take precedence, and explicit and built-in ask rules always ask the human. A tool is Read only when its server marks it read-only.
- A session never waits for MCP servers: a server's tools join the open root session when it settles, and a subagent or workflow agent keeps what it opened with. Only a prompt and print mode wait, each for a bounded time. No state exists in which there is no session yet, except the first-run login.
- Subagent definitions load only from `$KOPI_HOME/agents`, once at startup. A subagent's session has its own gate over the same rules and shares the mode holder unless its definition pins plan mode.
- A subagent never gets `Agent`, `SendMessage`, `Workflow`, `AskUserQuestion`, `ExitPlanMode` or `TaskStop`, never reaches the plan file, and its `Bash` never backgrounds.
- A workflow agent's session is opened as a subagent's is, from the same definitions, and never gets `Workflow`; the script reaches Kopi only through `agent()`.
- Only a bare allow rule or the human's `ultracode` makes `Workflow` callable in the main session; a bare deny removes it, and the classifier cannot grant it.

## State

- Kopi reads and writes only under its home (`$KOPI_HOME`, default `~/.kopi`). Never read or write `~/.pi`, `~/.pig`, `~/.claude` or any other tool's store, in code or in tests. A shared place outside the project (see Built in or configured), such as `~/.agents/skills`, is not another tool's store; Kopi only reads it.
- `trust.json` under Kopi's home holds trust decisions; the binary never writes `config.json`.
- `plans/` under Kopi's home holds one plan file per root session; Kopi never deletes them.
- `outputs/` under Kopi's home holds saved tool and command output, one folder per root session; Kopi removes old files at startup.
- Tests use `t.TempDir()`, synthetic credentials and no network, and synchronise on channels; a test of time runs in a `synctest` bubble and none sleeps on the real clock.

## Built in or configured

- The binary owns how Kopi works: mechanics, tool contracts and their limits, model-facing text about Kopi's own tools, the default look, and protection of Kopi's home and of the gate itself. These are constants, not config keys.
- The binary assumes nothing that differs from one user's machine to the next: no built-in list of paths outside Kopi's home, other tools' stores, credential locations, providers, models or personal rules. The user states those in `config.json`. A shared place outside the project, such as `~/.agents/skills`, is the exception, and Kopi only reads it.
- What agents share in one format and place is read there, in that format: a project's `AGENTS.md`, `.agents/skills` and `~/.agents/skills`, `.mcp.json` and the `mcpServers` entry shape. Kopi's home holds only what has no shared place, such as the global `AGENTS.md`, or what only Kopi reads. A place is shared when most peers read it. Kopi adds no fields of its own to a shared format; its extras live in `config.json`.
- A behaviour users reasonably set differently is a `config.json` key with its default in `config.Defaults()`. A flag that overrides a key is a config layer over the file, never a separate code path; a flag that adds to a list key (`--allowed-tools`, `--disallowed-tools`) is one more source after the file's.
- A setting or grant a main session runs with has one lifetime, set by where its value came from:
  - Config: `config.json` as read at start (defaults, then the file) and a flag that overrides or adds to one of its keys (`--model`, `--mode`, `--effort`, `--allowed-tools`, `--disallowed-tools`). Applies at every session open, new or resumed, whoever starts Kopi.
  - Typed: what the human gives a running Kopi (`/model`, `/effort`, `/add-dir`), or gives at start with a flag that has no key behind it (`--add-dir`, `--trust`). Replaces config until Kopi exits.
  - Authority: what the human grants a session (a mode switched to, the edits grant, `Workflow` made callable by `ultracode`). Ends with that session (see Authority).
  - Saved: the conversation and what is filed under its id. It may record a setting or a grant as conversation (a model or effort change, a mode line); none is read back.
- Nothing crosses: a saved session supplies no setting, a new session inherits no authority, and a command line Kopi gives something else to run (the terminal's resume command) carries only the session and the config flags.
- A trust decision and a sign-in are filed in Kopi's home on the human's word and outlive the process on purpose; they are none of these. `--trust` files nothing.
- A new flag, command or key is put in one lifetime when it is added.
- A flag that only picks the session to open or how the process runs (`--resume`, `--continue`, `--print`, `--log-level`) carries no setting and has no lifetime.
- Add a key only for a setting someone needs to change, never to move mechanics out of the binary.
- A number in the binary bounds what one call does or returns, or stops a runaway, and is a constant. The exception is a number sized to something outside Kopi (a model's context, a slow server): it becomes a key when someone hits it, not before.
- When it is unclear which side something is on, check what peer agents build in and follow the majority.

## Models

- The session model is `model`, else PiG's default model for a provider with a credential, chosen at each start and never saved; `/model` replaces it until Kopi exits. Code reads it at the moment of use and never keeps the value it had at start.
- A model key (`smallModel`, `classifier.model`, `workflows.model`, a definition's `model`) only picks a model; unset, it falls back at the moment of use, ending at the session model, so it follows `/model`. It never switches a feature on or off: a feature key does.
- A feature that calls a model takes it from a model key or the session model and resolves it per call, or once for a session it opens.
- What a model can do (reason and at which levels, search the web, read images) is read from the model resolved for that use, never from the one Kopi started with. A level the model lacks is clamped and an image it cannot read is left out; a call it cannot serve at all fails naming the model. A tool that exists only for a capable model is offered or withdrawn where the model is resolved: when a session opens and when `/model` switches it.
- Only `/model` changes the model of an open session, and only the main one's. What was asked of the session (its effort) is kept and applied to the new model, clamped to what it has; within a run a limit of the old model is never carried over. A subagent or workflow agent keeps the model and tools it opened with; one started later resolves again.
- A set model key is checked at start: its format always, its model and credential when its feature can run, and `smallModel`'s always. `/model` checks its argument the same way.
- What Kopi reads per provider is not fixed at start: plan limits are read for the session model's provider and follow `/model`, and a provider's model list is refreshed once a model of it is first used.

## Model-facing text

- The text Kopi ships, which users can add to but not change, is minimal: it says what exists and how it works, enough for the agent to use it. It steers only where one of Kopi's own mechanisms has a single intended use that a model gets wrong untold: plan mode ends in a plan presented for approval, an approved plan is carried out, a task whose end is reported is waited for by ending the turn, not polled, a command the sandbox blocked is rerun outside it before it is handed to the user, `ultracode` asks for work that agents check, delegated work is not redone, a timeout is not a yield. Such steering is one sentence in the narrowest place. Preferences are the user's to state in their instruction files. For a subagent tool, say what subagents are and how a call works; do not say to delegate as much as possible.
- A shipped sentence is the same for every user and is one an agent with an empty Kopi home needs to operate. A hint naming the tool's own way forward (`use offset=N to continue`) says how it works and stays.
- A fact is stated once, in the narrowest place: the result it applies to, else the parameter it describes, else the tool's description, else the preamble. The preamble never lists tools; the tools a session is given are the list.
- The prompt of a model Kopi itself calls (the approval classifier, `WebFetch`, `WebSearch`) is part of that feature's implementation and the binary's; users add to the classifier's through `classifier.instructions`.
- The classifier's shipped rules are drawn from peer reviewers and are the ones every user needs, with one sentence for plan mode. A rule for one user's case goes in `classifier.instructions`, which win over the shipped ones and lift the plan-mode sentence only when they name plan mode.
- Only the human's prompts count to the classifier as what the user asked for, never a prompt one agent gives another.
- The system prompt is built once per process from named parts, ordered from what changes least to most: Kopi's text, `$KOPI_HOME/AGENTS.md`, a trusted folder's instruction files, what MCP servers report. Nothing in it depends on the time, git state, the mode or the turn. The last part is the only one replaced while a session is open, once, when the last server has settled. Kopi's own text never depends on what servers report, only on whether any is configured.
- Never rewrite text the model has been sent: a mid-session change replaces or removes one named part through `internal/pigruntime`, or arrives as a message. Mode is enforced by the gate, not by prompt text.
- Whatever is listed for the model (tools, servers, files) is in a fixed order: sorted, or the order discovery defines; never map order.
- Instruction files are read once at startup, an added directory's when it is added. `internal/instruction` finds them; PiG places them.
- Skills are read once at startup; `internal/skill` finds the project folders and PiG loads them. The `Skill` tool's description lists them.
- Always-loaded text is what every session needs. Guidance for one tool goes in its description; what is needed only sometimes loads on demand, as deferred MCP tools do, and `Workflow` on its keyword or allow rule.
- Text is injected on an event, once; no per-turn reminders. Hidden text counts as told when the session reports that the model read it, never when it is handed over.
- Human input reaches the model in the order typed; the transcript shows what is in the session in session order, and input not in yet is shown above the composer until the event for its being read.
- Kopi sets no size budget on instruction files; text from an MCP server is capped.

## Style

- Keep implementations simple. Prefer an established, maintained library over hand-rolled code when one fits; do not add one for something trivial.
- State lives in the type that owns it, with the mutex that guards it beside it. A new concern in a package is a type of its own with its own lock; it takes what it needs as functions or a small interface and holds no pointer back to its owner. A field is added to a type only when that type's own methods read it under the lock it already has.
- A type with more than one lock states their order in its comment, and a lock taken inside another is in that order. A function that needs a lock held ends in `Locked` and says which; no other function has that suffix.
- State that is derived and read far more often than written is one immutable value swapped whole, never fields under several locks.
- A function is one phase of work; one with phases calls them by name. Two bools in a parameter list are an options struct, and so is a list the linter refuses.
- A package imports only packages below it: `cmd`, then the frontends, `internal/app`, `internal/pigruntime`, `internal/tool`, `internal/policy`. An interface is declared by the package that calls it.
- A rule a linter can hold is a setting in `.golangci.yml`, not a sentence here; a rule is never met with `//nolint`.
- Wrap errors with `%w` and word them `failed to …`. Put a package's sentinel errors in its `errors.go`.
- Log with `log/slog` only.
- Test with testify `assert`/`require` and hand-written fakes. A new test drives a type through its methods and does not take its locks. Each test file pairs with its source file. Test helpers shared across packages live in a `<pkg>test` sub-package.
- Comments carry only what the code cannot say.
