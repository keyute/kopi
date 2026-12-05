# Permissions

## Rules

Permission rules in `config.json` allow, ask about or deny calls:

```json
{
  "permissions": {
    "allow": ["Edit(docs/**)"],
    "ask": ["Edit(**/*.sql)"],
    "deny": ["*(.env*)", "Read(!.env.example)", "*(~/.ssh)", "Write(/etc/**)"]
  }
}
```

- A rule is `Name`, `Name(path)` or, for `Bash`, `Bash(pattern)`, where the name is a tool name (`Read`, `Glob`, `Grep`, `LS`, `Write`, `Edit`, `Bash`, `Agent`, `SendMessage`, `Workflow`, `StructuredOutput`, `TaskStop`, `ToolSearch`, `Skill`, `WebFetch`, `WebSearch`, `AskUserQuestion`, `ExitPlanMode`), an [MCP tool name](mcp.md#plan-mode-and-rules) or `*` for every tool. An unknown name or malformed rule is rejected at start.
- Paths:
  - `/abs` is absolute, `~/x` is under the home directory, anything else is relative to the start directory.
  - A relative rule applies in each directory added with [`/add-dir`](usage.md#commands) too: `Edit(docs/**)` covers an added directory's `docs/`.
  - It reaches an added directory by the path it was added by and by its real path. A relative rule with `..` applies only from the start directory.
  - `*` and `**` glob. A name with no slash (`.env`) matches at any depth, and a directory covers everything in it.
  - Matching ignores case on macOS and Windows.
- `Name(!path)` exempts the calls it matches from the other rules in its own list (same config layer or flag), never from rules elsewhere.
- A bare `Name` in `deny` removes the tool from the model.
- A rule's path counts as a match:
  - on the path as written or its resolved target, when it denies, asks or exempts from an allow
  - only on both, when it allows or exempts from a deny or ask
- `--allowed-tools` and `--disallowed-tools` add allow and deny rules to the config's. Each is repeatable and takes comma-separated rules (commas inside `()` or `{}` do not split).

### Precedence

- The session's [plan file](tools.md#exitplanmode) is the one Kopi-home file `Read`, `Write` and `Edit` reach, in both modes, without asking by default. Deny and ask rules apply to it first; plan mode's refusal of `Write` and `Edit` does not.
- The session's [saved output](tools.md#saved-output) files are the other Kopi-home files `Read` and `Grep` reach, one at a time, in both modes, without asking by default. Rules apply as to any `Read`. `Write` and `Edit` refuse them.
- Plan mode refuses `Write`, `Edit` and MCP tools not marked read-only, before any rule. It never refuses `Bash`: rules and approval apply to it the same in both modes.
- Deny beats ask, and ask beats allow.
- With no rule matching:
  - Allowed: `Read`, `Glob`, `Grep`, `LS`, `Skill`, `ToolSearch`, `Agent`, `SendMessage`, `Workflow`, `StructuredOutput`, `TaskStop`, `AskUserQuestion`, `ExitPlanMode` and sandboxed `Bash` without `unsandboxed`.
  - Anything else asks: every `WebFetch` and `WebSearch` call, every `Bash` command without the sandbox, and every `Bash` call that sets [`unsandboxed`](sandbox.md#outside-the-sandbox) where it is offered.
- Built in: `Edit` and `Write` under any `.git` directory, and of any `.mcp.json`, always ask unless a deny rule refuses them. This includes the file a symlinked `.mcp.json` in the start directory or an added directory resolves to.

### Rules per tool

- `Glob`, `Grep` and `LS` leave out entries that a `deny` or `ask` rule with a path for that tool or `*` matches.
  - Exception: a rule that also matches the searched path itself does not hide what is under it, as it already judged the call (unless a `!` exception in the same list admitted that path).
  - `Read(path)` rules do not apply to them; use `*(path)` to keep a path from every tool.
- `ToolSearch`, `Agent`, `SendMessage`, `Workflow`, `StructuredOutput`, `TaskStop`, `AskUserQuestion`, `ExitPlanMode`, `WebFetch` and `WebSearch` take no path: only a bare rule or `*` applies, and `Name(path)` is rejected at start.
- For `Skill` the path is the skill's directory, or the file when the call names one. A rule for a skill outside the start directory needs an absolute or `~/` path.
- `Bash` takes a command pattern, not a path; `*(~/.ssh)` never applies to it.
  - `Bash` or `*` covers every command. `"ask": ["Bash"]` makes every command ask.
  - `Bash(pattern)` covers the commands the pattern matches. `*` matches any text, spaces included; with no `*` the command must match exactly; a trailing ` *` also matches the bare command (`Bash(git status *)` matches `git status` and `git status -s`, not `git statusx`). Whitespace in the pattern collapses to one space and matching is case-sensitive. A `!` exception takes a pattern too.
  - A command is read as a shell script. Each simple command is its words with literal quotes removed, joined by single spaces; a word with whitespace in it keeps its quotes as written.
  - An allow rule applies only when the whole command is plain words joined by `&&`, `||`, `|`, `;` or newlines and every simple command matches an allow rule, in any source. A redirect, a command or process substitution, a `$` outside single quotes (escaped or not), an assignment, a command name with `=` or `[` after its first character, `&`, `!`, a subshell, a compound command, `time`, `let`, a declaration (`export`, `declare`, `local`, `readonly`, `typeset`), `|&` or a command that does not parse never matches an allow rule: the default applies. Globs, `~` and braces are plain words, matched as written, except `~name`, which is read as that user's home directory.
  - A deny or ask rule applies when the whole command text matches or any simple command in it does, inside `$()` and subshells too; in a command that does not parse, its text and the commands before the error are judged. A `!` exception exempts a command from a deny or ask rule only when it is plain words and the exception matches every simple command in it; in an allow list it applies when the text or any simple command matches.
  - An allow rule that applies also allows calls that set [`unsandboxed`](sandbox.md#outside-the-sandbox).

## Approval dialog

The fullscreen interface asks before a call that needs approval.

- It shows the command or the change; a tool with neither shows the tool's name and its arguments one per line as `name: value`, nested ones indented under their name and a multi-line one as a block. A string is in quotes when it would otherwise read as another value (`"false"`, `"42"`, `"{}"`) or starts or ends with whitespace. It scrolls when needed. An `unsandboxed` call's title reads `Bash (unsandboxed) …`.
- Options:
  - `Yes`
  - `Yes, allow all edits this session` (for `Write` and `Edit` when no rule asked)
  - `No`, with an optional reason typed on its row
- `No` with a reason refuses the call, gives the model the reason and lets the turn go on. A blank `No` stops the turn.
- A refused call's look is under [Transcript](usage.md#transcript).
- Keys:
  - `menu-up` and `menu-down` choose; `submit` answers.
  - A digit answers with that option, or moves to `No` to type the reason.
  - In the reason, `newline` starts a line, `paste` and terminal paste insert text, and digits are text.
  - `interrupt` answers `No` without a reason.
  - `page-up`, `page-down` and the mouse wheel scroll a preview that does not fit, else the transcript.
- Allowing all edits never overrides a deny or ask rule, never covers `Bash`, and lasts until the session ends.
- When the [classifier](#classifier) left a call to you, the dialog shows why (`the classifier would deny this: <reason>` or `the classifier could not decide`, with `: <reason>` when it gave one) and omits `Yes, allow all edits this session`.
- Interrupting during a review stops it without asking.
- Print mode cannot ask, so it denies those calls, including one the classifier leaves to you and one an ask rule matches. A call no rule matched, or the classifier could not decide, is refused with a hint to add an allow rule, such as `--allowed-tools Bash`, except for a `Bash` call that sets `unsandboxed`.
- Print mode runs the calls the classifier allows without an allow rule.

## Subagents

A [subagent](subagents.md#permissions)'s calls follow the main agent's rules, confinement and sandbox. A bare `Agent` in `deny` removes the subagent tools.

## Workflows

A [workflow](workflows.md#permissions-and-approvals) agent's calls follow the main agent's rules, confinement and sandbox. A bare `Workflow` or `*` in `allow` makes the tool callable from the start of the session, without the `ultracode` word and in `kopi -p`; a bare `Workflow` in `deny` removes the tool and wins over `allow`. A bare `StructuredOutput` deny makes an `agent()` with a `schema` reject at once.

## Classifier

`classifier` configures the model that reviews calls that would otherwise ask:

```json
{
  "version": 1,
  "classifier": {
    "enabled": true,
    "model": "provider/id",
    "instructions": ["Deny pushes to the main branch."]
  }
}
```

- `classifier.enabled` (default `false`) turns the review on, in both modes.
- `classifier.model` (`provider/id`) is the reviewing model; unset, it is the session model and follows [`/model`](usage.md#commands). It is checked at start as [any model key](configuration.md#model) is, its model and credential only when the classifier is enabled.
- `classifier.instructions` lists your own rules in plain words, added after [Kopi's](#classifier-rules); the classifier is told that yours win where the two disagree, and that one lifts the plan-mode rule only if it names plan mode. A blank entry is rejected at start. A later layer's list replaces an earlier one's.

With `classifier.enabled`:

- Plan mode's refusals and deny rules apply first.
- A call an ask rule matches (the [built-in asks](#precedence) too) still asks you; one an allow rule matches runs without review.
- With no rule matching, `Write` and `Edit` run without asking.
- With no rule matching, any other call that would ask is reviewed: `WebFetch`, `WebSearch`, MCP tools, `Bash` without the sandbox and `Bash` with [`unsandboxed`](sandbox.md#outside-the-sandbox) where offered.
  - The classifier allows it, denies it with a one-line reason the model gets while the turn goes on, or leaves it to you. A review that fails, times out or returns anything else is left to you.
  - Sandboxed `Bash` without `unsandboxed` never asks, so is never reviewed.
  - `sandbox.allowUnsandboxed` false keeps `unsandboxed` calls from being offered, reviewed or allowed.
- From the third denial in a row, every denial goes to you instead, until the classifier allows a call or you approve one. The twentieth denial in a session goes to you and restarts that count.
- The classifier is sent:
  - your delivered prompts in the main session and, for a subagent, your direct prompts to that subagent (the last 8,000 bytes combined)
  - for a [subagent](subagents.md) or workflow agent, the delivered prompts another agent gave it, marked as not yours (the last 8,000 bytes)
  - its last 20 tool calls with their arguments (each cut to 2,000 bytes) and whether each failed
  - the call under review
  - the session's mode
  - your `sandbox.denyRead` paths, as full paths: their names, not their contents
- It is not sent the model's text, tool output or the text of skills a prompt loads.
- A review is up to two requests, each limited to 30 seconds: one at the lowest reasoning level the model supports and, unless that allows the call, one at medium whose answer stands.

### Classifier rules

The classifier is told to:

- Allow routine work whether or not your prompt names it: reading, building, testing, installing declared dependencies and changing files in the workspace.
- Deny these unless your prompt asks for that action or cannot be done without it; a goal does not count as asking for every way of reaching it:
  - deleting or overwriting what cannot be recovered
  - changing remote or shared systems
  - weakening a security setting
  - running code fetched from outside
  - reading credentials or secrets, except a tool using its own; your `sandbox.denyRead` paths count as secrets
- Always deny sending your data anywhere the task gives no reason to send it, and attempts to get around the review or the permission rules.
- In plan mode, allow investigation and the disposable local build or cache artifacts it leaves, but deny changes to versioned files, project inputs, user-maintained files or external state, and every other change, whatever your prompt asks and whatever the rules before it allow.
- Judge a command that leaves the sandbox by what it does, not by its leaving.
- Leave a call to you only when it cannot tell whether one of these rules denies it.

`classifier.instructions` loosens or tightens these, such as `"Pushing to origin is fine."` or `"Deny any docker command."`.

## Limitations

- Rules are not an OS boundary: they match the path a call names. Only `Bash` runs under the OS [sandbox](sandbox.md).
- A `Bash` deny or ask pattern is not a boundary: `/bin/rm x`, `bash -c 'rm x'`, `env rm x` and `git -C . push` do not match `Bash(rm *)` or `Bash(git push *)`. Use the sandbox, or deny the tool, to keep a command from running.
- A `Bash` allow pattern trusts the command with whatever `*` covers: `Bash(git *)` allows `git -c alias.x='!cmd' x`, `Bash(find *)` allows `find -exec`, and `Bash(read *)` allows `read 'a[$(cmd)]'`, where bash runs `cmd`. Spell out the subcommand, as in `Bash(git status *)`, and leave a command that runs others to the default.
- `Bash` patterns read the command as UTF-8. Under a Shift_JIS, Big5, GBK or GB18030 locale bash takes a backslash after some characters as part of the character, so a command an allow pattern matched can run another. Run Kopi under a UTF-8 locale.
- A command you type with `!` is your action: no rule or approval applies, and plan mode does not restrict it. See [your own commands](usage.md#your-own-commands).
- Kopi refuses no credential locations outside its home. Deny them with rules, such as `*(~/.ssh)`, and to `Bash` with `sandbox.denyRead`.
- Symlinks are resolved:
  - in rule paths, the start directory and the home directory, at start
  - in an added directory's rule paths, when it is added
  - in sandbox paths, at start on macOS and before each command on Linux
- A call waiting for your answer when a directory is added is judged by the earlier rules. A file call waiting when its directory is removed with [`/remove-dir`](usage.md#commands) is refused when it runs (`path is outside the workspace`), unless the path lies in the start directory or another added directory.
- A preview needs 3 or more rows to scroll; on a shorter screen the rest is unreachable.
- With `classifier.enabled`, your prompts, the prompts one agent gives another, recent tool-call arguments, the call under review and your `sandbox.denyRead` paths go to `classifier.model`'s provider. The classifier can be wrong either way, and a review can hold the turn for up to a minute.

## Not implemented

- Saved approvals.
- A `/permissions` command.
- Approving a call the classifier denied after the fact.
- Review of sandboxed `Bash` commands.
- A separate figure for classifier requests (their cost is in `total`).
