# Workflows

A workflow is a JavaScript script the main agent writes to start agents and combine their results while it goes on with other work. The script runs in the background; when it ends, the agent is told the value it returned.

## Turning it on

- Type the whole word `ultracode` (any case) in a prompt to the main agent. That makes `Workflow` callable for the rest of the session, and the status line shows `ultracode`. It does not count inside an `@` reference, a skill command or a control command such as `/plan ultracode`; `ultracoder` does not match. A prompt typed in a [subagent's view](subagents.md#views) does not turn it on. `/new` and `/resume` start with it off.
- A bare `Workflow` or `*` rule in `allow` (`--allowed-tools Workflow`) makes it callable from the start of every session, in both interfaces. `kopi -p` has no typed prompt, so only this rule turns it on there.
- A bare `Workflow` rule in `deny` removes it, and wins over `allow`.

`Workflow` works in plan mode and runs without asking unless a rule asks or denies it.

## The script

The agent writes the script; its launch row opens to it. A script starts agents with `agent()`, runs them together with `parallel()` or in stages with `pipeline()`, and groups them in the [progress dialog](#progress-dialog) with `phase()`. An agent can be made to return a value of a given shape, through the `StructuredOutput` tool; denying that tool fails those agents.

The script itself has no files, network, timers or imports. It is limited to 128 MiB of memory and 1000 `agent()` calls in all, and an `agent()` call with an unknown option or an empty prompt is rejected. What the script returns reaches the model with no length limit. With it come the errors that `parallel()` and `pipeline()` turned into `null`: the first line of each, up to 20, and a count of the rest.

## Workflow agents

A workflow agent is not a [subagent](subagents.md): it runs the one prompt and returns the reply. It has no task or footer row, cannot be messaged and is not among the 20 subagents.

- Without `agentType` it has the instruction files, the default effort and all tools available to workflow agents. With one it uses that [definition](subagents.md#format)'s effort, tool list, `instructions`, `mode` and prompt; an unknown name makes `agent()` reject. No definitions are needed.
- It never gets `TaskList`, `TaskStop` or `TaskWait`, nor a tool [a subagent never gets](subagents.md#what-a-subagent-gets). Its `Bash` runs only in the foreground. Its `Read` and `Grep` reach the session's [saved output](tools.md#saved-output).
- Its model is the definition's `model`, else [`workflows.model`](#configuration), else the session's model.
- Its calls follow the main agent's [permission rules](permissions.md#rules), workspace confinement, [sandbox](sandbox.md) and mode, as a subagent's do. Nothing isolates concurrent agents writing in the same working directory.
- An approval dialog names the agent: `workflow #2 auth t3 › Bash npm test` (agent number, label, task id); requests queue. `No` without a reason stops that agent only: its `agent()` rejects, as when you [stop it](#progress-dialog). `Yes, allow all edits this session` covers workflow agents too.

## Configuration

| Key | Meaning |
| --- | --- |
| `workflows.model` | `provider/id` of the model of agents without a definition `model`; default: the session's model. [Checked at start](configuration.md#model) like every model key |
| `workflows.maxWorkflows` | Workflows running at once, default 4, at least 1; a further `Workflow` call is refused with an error naming the limit |
| `workflows.maxAgents` | Agents of one workflow running at once, default 16, at least 1; the rest wait |

## What you see

The call returns a task id such as `t3` and its row opens to the script; the end row opens to the returned value. The main agent can wait for the end with [`TaskWait`](tools.md#background-tasks). The agents' cost contributes to [`$total`](configuration.md#model-and-usage-segments) and `/usage` as they run.

A workflow is a [background task](tools.md#background-tasks): `/tasks` lists it as `workflow › <description>`, stops it with the [`stop-agent`](configuration.md#keys) key and opens its progress dialog with Enter. It stops on `/new`, `/resume` and exit, does not survive a restart, and `kopi -p` waits for a running one and prints the reply that follows its result.

### Footer row

While a workflow runs, it has a row with the [agent rows](subagents.md#agent-rows); [`rows.workflow`](configuration.md#default-layouts) sets what it shows. Enter opens the progress dialog and `stop-agent` stops the workflow.

### Progress dialog

Open the dialog from the footer row or `/tasks`; there is no `/workflows` command. It lists agents by phase and stays available after the workflow ends, until `/new`, `/resume` or exit. [`rows.workflowAgent`](configuration.md#default-layouts) sets the agent list layout.

Enter opens the selected agent's view once it has started. [`stop-agent`](configuration.md#keys) stops only the selected agent, if queued or running. The script goes on without its result if it handles that, as `parallel()` and `pipeline()` do; otherwise the workflow fails.

### Viewing an agent

The view is watch-only: nothing can be typed, and Esc returns to the dialog.
