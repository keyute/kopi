// Package pigruntime is Kopi's runtime over PiG: it opens sessions, runs
// turns and connects MCP servers and providers, in Kopi's terms.
//
// The rules below hold across the package; a change keeps them or changes
// them here.
//
//   - `internal/pigruntime` may use PiG's `mcp` client packages and, from `coding/mcpext`, only what works without the extension: a server connection, OAuth credentials and sign-in, and result conversion. Never register the extension, load its config, or use its tool definitions, commands or prompt sections: they read PiG's `mcp.json` and run tools outside `Gate.Admit`.
//   - Create every PiG session with every input explicit: agent dir, in-memory settings, `coding.NoResources`, the system prompt as sections, `SkipBuiltinTools`, and explicit tool names for both `AllowedTools` and `InitialActiveToolNames`. A nil there turns on ambient discovery, PiG's stock prompt or stock tools. A root session's `AllowedTools` also takes one `mcp__<server>__*` pattern for each MCP server whose tools can join it later (none is added when nothing can load them). The one exception is the session `Runtime.DefaultModel` creates only to read PiG's default model: in memory, no model, `coding.NoResources`, `NoTools: "all"`, never prompted, closed at once. Never name a prompt part `tools` or `rules`; PiG rewrites those.
//   - The runtime has one PiG extension of Kopi's own, which holds tool registrations only: no handlers, commands, flags or resources. A root session's tools that are not always callable (MCP tools, `WebSearch`, `Workflow`) are registered there with deferred exposure, so a tool can join an open session and only Kopi makes a tool callable. Their calls go through `Gate.Before` and `Gate.Admit` like any other. A subagent's or workflow agent's session takes every tool at open and none later.
//   - Skills are loaded by a PiG resource loader that is never attached to a session and is created with every input explicit and the project untrusted; sessions keep `coding.NoResources`.
//   - List sessions with `Runtime.Sessions` and observe a session with `Subscribe`. Never call `Session.ListSessions` (it resolves PiG's default agent dir, not the runtime's) or `Session.Events` (an undrained channel stalls the agent loop).
//   - A workaround for PiG behaviour lives in `internal/pigruntime` with a comment naming that behaviour. Recheck them when PiG is bumped.
//   - `internal/pigruntime`'s exported API is stated in Kopi's terms; nothing exported may exist only because of how PiG works internally.
//   - What a person reads is Kopi's: the name a sign-in shows where PiG takes one, and PiG's messages that name its own commands, reworded in `reword.go`. What a provider reads (user agent, `originator`, attribution headers) is PiG's; no code changes it.
package pigruntime
