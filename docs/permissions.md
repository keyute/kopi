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

`--allowed-tools` and `--disallowed-tools` add allow and deny rules to the config's. Each is repeatable and takes comma-separated rules (commas inside `()` or `{}` do not split).

A rule is `Name`, `Name(path)` or, for `Bash`, `Bash(pattern)`. The name is a tool name from [Rules per tool](#rules-per-tool), an [MCP tool name](mcp.md#tool-names-plan-mode-and-rules) or `*` for every tool. An unknown name or a malformed rule stops Kopi at start. An MCP name is checked only for its form, so a mistyped one matches nothing. A bare `Name` in `deny` removes the tool from the model.

- `/abs` is an absolute path, `~/x` is under the home directory, anything else is relative to the start directory. A relative rule also applies in each directory added with [`/add-dir`](usage.md#add-dir-and-remove-dir), by the path it was added by and by its real path; a relative rule with `..` applies only from the start directory.
- `*` and `**` glob. A name with no slash (`.env`) matches at any depth, and a directory covers everything in it. Matching ignores case on macOS and Windows.
- `Name(!path)` exempts the calls it matches from the other rules in its own list (same config layer or flag), never from rules elsewhere.
- A rule's path matches the path as written or its resolved target when it denies, asks or exempts from an allow. It must match both when it allows or exempts from a deny or ask.

### Precedence

Deny beats ask, and ask beats allow. Plan mode refuses `Write` and `Edit` (except on the plan file) and MCP tools not marked read-only, before any rule; it never refuses `Bash`, which follows the rules and approval the same in both modes.

In either mode, these defaults apply to calls that were not refused and match no rule:

- Allowed: `Read`, `Glob`, `Grep`, `LS`, `Skill`, `ToolSearch`, `Agent`, `SendMessage`, `Workflow`, `StructuredOutput`, `TaskList`, `TaskStop`, `TaskWait`, `AskUserQuestion`, `ExitPlanMode` and sandboxed `Bash` without `unsandboxed`.
- Everything else asks: `Write`, `Edit`, every `WebFetch`, `WebSearch` and MCP call, every `Bash` command without the sandbox, and every `Bash` call that sets [`unsandboxed`](sandbox.md#outside-the-sandbox) where it is offered.

Two built-ins sit above the defaults. `Edit` and `Write` under any `.git` directory, and of any `.mcp.json` (including the file a symlinked `.mcp.json` in the start directory or an added directory resolves to), always ask unless a deny rule refuses them. The session's [plan file](tools.md#exitplanmode) and [saved output](tools.md#saved-output) are reachable without asking (`Read` and `Grep` for output); deny and ask rules still apply to them first.

### Rules per tool

| Tool | `Name(…)` matches |
| --- | --- |
| `Read`, `Write`, `Edit` | A file path |
| `Glob`, `Grep`, `LS` | A path |
| `Skill` | The skill's directory, or the file when the call names one; a skill outside the start directory needs an absolute or `~/` path |
| `Bash` | A command pattern, not a path |
| `Agent`, `SendMessage`, `Workflow`, `StructuredOutput`, `TaskList`, `TaskStop`, `TaskWait`, `ToolSearch`, `AskUserQuestion`, `ExitPlanMode`, `WebFetch`, `WebSearch` | Nothing: only a bare rule or `*` applies, and `Name(path)` is rejected at start |

- `Glob`, `Grep` and `LS` leave out entries that a `deny` or `ask` rule with a path for that tool or `*` matches. `Read(path)` rules do not apply to them; use `*(path)` to keep a path from every tool.
- Path rules, `*(~/.ssh)` included, never apply to `Bash`.

### Bash patterns

`Bash` or `*` covers every command: `"ask": ["Bash"]` makes every command ask. `Bash(pattern)` covers the commands the pattern matches.

- `*` matches any text, spaces included. With no `*` the command must match exactly. A trailing ` *` also matches the bare command: `Bash(git status *)` matches `git status` and `git status -s`, not `git statusx`.
- Whitespace in the pattern collapses to one space, and matching is case-sensitive.
- A command is read as a shell script. Each simple command is its words joined by single spaces, with literal quotes removed except around a word with a space in it. Globs, `~` and braces are plain words, matched as written (except `~name`, read as that user's home directory).

A `Bash(pattern)` allow rule applies only when the whole command is plain words joined by `&&`, `||`, `|`, `;` or newlines and every simple command matches an allow rule. Anything else never matches such a rule, so the default applies unless a bare `Bash` or `*` allows it: redirects, command and process substitution, `$` outside single quotes, assignments, `&`, `!`, subshells, compound commands such as `if`, `time`, `let`, declarations (`export`, `declare`, `local`, `readonly`, `typeset`), `|&`, and a command that does not parse.

A deny or ask rule applies when the whole command text matches or any simple command in it matches, inside `$()` and subshells too. In a command that does not parse, its text and the commands before the error are judged. A `!` exception exempts a command from a deny or ask rule only when the command is plain words and the exception matches every simple command in it.

An allow rule that applies also allows calls that set [`unsandboxed`](sandbox.md#outside-the-sandbox), in plan mode too: `Bash`, `*`, `--allowed-tools Bash` or a `Bash(pattern)` that matches the command. `sandbox.allowUnsandboxed` false stops them.

## Approval dialog

The fullscreen interface asks before a call that needs approval; [while you have a draft](usage.md#keys) the dialog waits until you send or clear it. It shows the command or the change, or for other tools the name and arguments. In a terminal of a few rows it can show its options without what it asks about; enlarge the terminal before answering. The options are:

- `Yes`
- `Yes, allow all edits this session`, for `Write` and `Edit` when no rule asked. It never overrides a deny or ask rule, never covers `Bash`, and lasts until the session ends.
- `No`, with an optional reason typed on its row. A reason refuses the call, gives the model the reason and lets the turn go on. A blank `No`, or Esc, stops the turn.

An approval answers one call. Kopi saves nothing to allow it later; add an allow rule to keep one. An `unsandboxed` call's title reads `Bash (unsandboxed) …`. In [print mode](usage.md#print-mode) a call that would ask is refused; unless an ask rule matched, adding an allow rule such as `--allowed-tools Bash` lets it run.

## Classifier

`classifier` configures a model that reviews calls that would otherwise ask. It is off by default.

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

| Key | Type | Default | What it does |
| --- | --- | --- | --- |
| `classifier.enabled` | boolean | `false` | Turns the review on, in both modes |
| `classifier.model` | `provider/id` | the session model | The reviewing model, see [`model`](configuration.md#model) |
| `classifier.instructions` | list of strings | empty | Your own rules in plain words, added after Kopi's. A blank entry stops Kopi at start; a later layer's list replaces an earlier one's |

With `classifier.enabled`:

- Plan mode's refusals and deny rules apply first. A call an ask rule matches (the built-in asks too) still asks you, and one an allow rule matches runs without review.
- With no rule matching, `Write` and `Edit` run without asking.
- Any other call that would ask is reviewed: `WebFetch`, `WebSearch`, MCP tools, `Bash` without the sandbox and `Bash` with `unsandboxed`. Sandboxed `Bash` never asks, so is never reviewed.
- The classifier allows the call, denies it with a one-line reason the model gets while the turn goes on, or leaves it to you. A review that fails or times out is left to you, and the approval dialog says why.
- From the third denial in a row, every denial goes to you instead, until the classifier allows a call or you approve one. The twentieth denial in a session goes to you and restarts that count.

A review is up to two requests of 30 seconds each and can hold the turn for up to a minute. It goes to `classifier.model`'s provider and sends:

- your prompts in the main session and, for a subagent, also your direct prompts to it (the last 8,000 bytes combined)
- for a subagent or workflow agent, the prompts another agent gave it, marked as not yours (the last 8,000 bytes)
- the last 20 tool calls with their arguments (each cut to 2,000 bytes) and whether each failed
- the call under review and the session's mode
- your `sandbox.denyRead` paths, as full paths: their names, not their contents

It is not sent the model's text, tool output or the text of skills a prompt loads.

### Classifier rules

Kopi's shipped rules tell the classifier to:

- Allow routine work whether or not your prompt names it: reading, building, testing, installing declared dependencies and changing files in the workspace.
- Deny deleting or overwriting what cannot be recovered, changing remote or shared systems, weakening a security setting, running code fetched from outside, and reading credentials or secrets other than a tool's own, unless your prompt asks for that action or it cannot be done without it.
- Always deny sending your data anywhere the task gives no reason to send it, and attempts to get around the review or the permission rules.
- Judge a command that leaves the sandbox by what it does, not by its leaving.
- In plan mode, allow investigation and the disposable build or cache artifacts it leaves, and deny every change to versioned files, project inputs, user-maintained files or external state.

Only your own prompts count as what you asked for, never a prompt one agent gives another. `classifier.instructions` win over the shipped rules where the two disagree (`"Pushing to origin is fine."`); they lift the plan-mode rule only when they name plan mode.

## Limitations

- Rules are not an OS boundary: they match the path a call names. Only `Bash` runs under the OS [sandbox](sandbox.md).
- A `Bash` deny or ask pattern is not a boundary: `/bin/rm x`, `bash -c 'rm x'`, `env rm x` and `git -C . push` do not match `Bash(rm *)` or `Bash(git push *)`. Use the sandbox, or deny the tool, to keep a command from running.
- A `Bash` allow pattern trusts the command with whatever `*` covers: `Bash(git *)` allows `git -c alias.x='!cmd' x`, `Bash(find *)` allows `find -exec`, and `Bash(read *)` allows `read 'a[$(cmd)]'`, where bash runs `cmd`. Spell out the subcommand, as in `Bash(git status *)`, and leave a command that runs others to the default.
- Under a Shift_JIS, Big5, GBK or GB18030 locale, a command an allow pattern matched can run another. Run Kopi under a UTF-8 locale.
- A command you type with `!` is your action: no rule or approval applies, and plan mode does not restrict it. See [your own commands](usage.md#your-own-commands).
- Kopi refuses no credential locations outside its home. Deny them with rules, such as `*(~/.ssh)`, and to `Bash` with `sandbox.denyRead`.
- Symlinks in rule paths, the start directory, the home directory and, on macOS, sandbox paths are resolved at start; an added directory's, when it is added.
- A call waiting for your answer when a directory is added is judged by the earlier rules. A file call waiting when its directory is removed with [`/remove-dir`](usage.md#add-dir-and-remove-dir) is refused when it runs, unless the path lies in the start directory or another added directory.
- With `classifier.enabled`, the classifier can be wrong either way.
