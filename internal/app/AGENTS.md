# internal/app rules

## Sessions

- A saved session supplies no setting. Every session opens with the config and its flags; what the human typed (`/model`, `/effort`, `/add-dir`) lasts until Kopi exits; what they granted a session (mode, edits, `Workflow`) ends with it.
- There is always a session, except during the first-run login. In the fullscreen interface, opening one never waits for MCP servers.
- Leave conversation history to PiG’s summary. After compaction, restore the constraints and session state the model needs but cannot reliably recover. For details a callable tool can retrieve, mention only what the model needs to know to look.

## Print mode

- Print mode is the same controller with no human. Tools, rules, config, the sandbox and model-facing text stay the same, except what needs a person or a terminal, or says when the run ends.
- It never waits for a person: a call that would ask is denied. Its prompt is sent as written, so nothing in it is a command or a grant.
- Only `fullscreen` in `cmd/root.go` and `Config.Unattended` in `internal/app` say which interface runs. A nil part, such as the plan store, never stands in for that.

## Models

- Resolve the model and what it can do when they are used, never at start. An open subagent or workflow agent keeps the model and tools it opened with.
- A model key only picks a model and falls back to the session model. A separate key turns the feature on or off.
- Keep the effort that was asked for and clamp it to the model in use. Leave out an image it cannot read; fail naming the model when it cannot serve a call at all.
