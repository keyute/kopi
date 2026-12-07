# internal/pigruntime rules

## Sessions

- Create every PiG session with every input explicit: agent dir, in-memory settings, `coding.NoResources`, the system prompt as sections, `SkipBuiltinTools`, and explicit tool names for both `AllowedTools` (plus a pattern per joining MCP server) and `InitialActiveToolNames`. A nil there turns on ambient discovery, PiG's stock prompt or stock tools. The one exception is the session `DefaultModel` opens to read PiG's default model, which is never prompted.
- Never name a prompt part `tools` or `rules`; PiG rewrites those.
- A root session's tool that is not always callable (an MCP tool, `WebSearch`, `Workflow`) is registered in Kopi's one PiG extension with deferred exposure, so only Kopi makes it callable. That extension holds nothing else.
- A subagent's or workflow agent's session takes every tool at open and none later.
- Model-written scripts run only through `RunScript`, over PiG's `codemode`.

## MCP

- Use PiG's `mcp` client packages and, from `coding/mcpext`, only what works without the extension: a server connection, OAuth credentials and sign-in, and result conversion.
- Never register the extension, load its config, or use its tool definitions, commands or prompt sections: they read PiG's `mcp.json` and run tools outside `Gate.Admit`.

## What Kopi words

- The exported API is stated in Kopi's terms; nothing exported may exist only because of how PiG works internally.
- A workaround for PiG behaviour lives in this package with a comment naming that behaviour. Recheck them when PiG is bumped.
- What a person reads is Kopi's: the name a sign-in shows where PiG takes one, and PiG's messages that name its own commands, reworded in `reword.go`.
- What a provider reads (user agent, `originator`, attribution headers) is PiG's; no code changes it.
