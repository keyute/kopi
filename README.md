<p align="center"><img src="docs/assets/banner.png" width="640" alt="A terminal prompt typing kopi, next to the Kopi mascot: a smiling bag of iced kopi tied with a purple string"></p>

# Kopi

> **kopi** *(n.)*: coffee, in Singapore.
>
> Send a prompt, go for a kopi, come back to click approve.

Kopi is a terminal coding agent in Go, one binary, built on [PiG](https://github.com/Pi-in-Go/PiG), with subagents, workflows, permission rules and an OS sandbox.
It starts in plan mode and asks before acting outside the sandbox.

## Install

With [Homebrew](https://brew.sh/) on macOS or Linux:

```sh
brew install keyute/tap/kopi
```

Or [build from source](docs/development.md#build).

## Quick start

```sh
kopi
```

On first start, Kopi asks which [provider](docs/providers.md#login) to log in to, then opens a session on its default model. If it finds a credential in your environment, such as an API key, it skips the login. To choose the model yourself, set [`model`](docs/configuration.md#model).

Sessions start in plan mode; Shift+Tab or `/execute` switches to execute mode.

For one prompt without the interface, use print mode:

```sh
kopi -p "explain main.go"
git diff | kopi -p "review this"
```

Print mode never asks you to log in: start `kopi` once first, or run `kopi login <provider>`.

## Documentation

- [Usage](docs/usage.md): fullscreen and print mode, commands, keys
- [Configuration](docs/configuration.md): `config.json`, key bindings, status line, themes
- [Providers](docs/providers.md): login, models, plan limits
- [Tools](docs/tools.md): modes, built-in tools, background tasks, web tools
- [Permissions](docs/permissions.md): rules, approval dialog, classifier
- [Sandbox](docs/sandbox.md): the OS sandbox for `Bash`
- [MCP servers](docs/mcp.md)
- [Trust and instructions](docs/trust.md): folder trust, `AGENTS.md`
- [Skills](docs/skills.md)
- [Subagents](docs/subagents.md)
- [Workflows](docs/workflows.md)

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## Credits

- Built on [PiG](https://github.com/Pi-in-Go/PiG) by Michael Kinsy (MIT).
- The macOS sandbox policy is adapted from [OpenAI Codex](https://github.com/openai/codex) (Apache-2.0); its `LICENSE` and `NOTICE` are in `internal/sandbox/codex/`.
- The Linux sandbox and domain rules are adapted from Anthropic's [sandbox-runtime](https://github.com/anthropics/sandbox-runtime) (Apache-2.0); its `LICENSE` is in `internal/sandbox/srt/`.

## License

MIT, see `LICENSE`.
