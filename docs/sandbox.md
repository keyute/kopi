# Sandbox

`Bash` runs inside an OS sandbox when one is available, unless `sandbox.enabled` is `false`: `sandbox-exec` on macOS, `bwrap` on Linux. Each command is sandboxed separately. See [tools](tools.md#bash) for `Bash` itself.

## Requirements

- The sandbox exists only on macOS and on Linux on amd64 and arm64.
- Linux needs `bwrap` on `PATH` and unprivileged user namespaces. Containers that forbid them have no sandbox, and Ubuntu 24.04 restricts them through AppArmor until `bwrap` has an AppArmor profile or `kernel.apparmor_restrict_unprivileged_userns` is `0`.
- It is unavailable when Kopi itself runs inside a Seatbelt sandbox, as profiles do not nest; tools that apply their own sandbox (`swift build`) fail inside it for the same reason.

## Configuration

```json
{
  "version": 1,
  "sandbox": {
    "allowWrite": ["~/Library/Caches/go-build"],
    "denyRead": ["~/.ssh"],
    "network": false,
    "allowDomains": ["github.com", "*.github.com", "registry.npmjs.org:443"],
    "denyDomains": ["gist.github.com"],
    "allowLocalBinding": false,
    "allowUnsandboxed": true
  }
}
```

| Key | Type | Default | What it does |
| --- | --- | --- | --- |
| `sandbox.enabled` | boolean | unset | `true` refuses to start when the sandbox is unavailable; `false` runs `Bash` without it; unset uses it when available, else warns and runs `Bash` without it |
| `sandbox.allowWrite` | list of paths | empty | Paths outside the start directory a command can write |
| `sandbox.denyRead` | list of paths | empty | Paths a command cannot read, write, rename or remove |
| `sandbox.network` | boolean | `false` | Allows IP networking |
| `sandbox.allowDomains` | list of hosts | empty | Hosts commands may reach while `sandbox.network` is false, see [Network](#network) |
| `sandbox.denyDomains` | list of hosts | empty | Hosts refused even when `sandbox.allowDomains` lists them |
| `sandbox.allowLocalBinding` | boolean | `false` | macOS only: commands can listen on a port and connect to any port on this machine |
| `sandbox.allowUnsandboxed` | boolean | `true` | Offers `Bash` the [`unsandboxed`](#outside-the-sandbox) parameter |

`sandbox.allowWrite` and `sandbox.denyRead` take plain paths, no globs: `/abs` is absolute, `~/x` is under the home directory, anything else is relative to the start directory. So `.env` means only `<start directory>/.env`, unlike in a [rule](permissions.md#rules). With `sandbox.network` true, `sandbox.allowDomains` and `sandbox.denyDomains` stop Kopi at start. A later layer's list replaces an earlier one's.

Without the sandbox, `Bash` runs only after approval or when an allow rule or the [classifier](permissions.md#classifier) allows it, in both modes. `Read`, `Glob`, `Grep` and `LS` work the same either way.

## Write

A command can write only in the start directory, `/tmp`, the temp directory and the `sandbox.allowWrite` paths.

- In the start directory's `.git`, a command cannot write the files that choose git's config and hooks (`hooks`, `config`, `config.worktree`, `commondir`, `worktrees`, `modules`) on macOS, or anything on Linux. A file named `HEAD` directly in the start directory is not writable on Linux, or on macOS when there is no `.git`.
- A command cannot create, write, rename or remove the start directory's `.mcp.json` or its symlink target. On macOS this holds for `.mcp.json` in any letter case and any directory. Git operations that change a protected `.mcp.json` fail.
- In plan mode nothing in the start directory is writable, including `sandbox.allowWrite` paths inside it; see [modes](tools.md#modes).
- A directory added with [`/add-dir`](usage.md#add-dir-and-remove-dir) is a write root like the start directory, with the same protection, read-only in plan mode. `/remove-dir` removes it for later commands; a running command keeps its profile.

## Read

A command can read everything except Kopi's home (so not [saved output](tools.md#saved-output), which the model reads with `Read`) and the `sandbox.denyRead` paths. It cannot write, rename or remove those paths either.

## Network

Network access is off by default. A command gets it only through these settings:

- `sandbox.network` true: IP networking. On Linux a command then shares the host network, including host loopback.
- `sandbox.allowDomains`: an HTTP proxy inside Kopi connects only to hosts that an `allowDomains` entry matches and no `denyDomains` entry does.
- `sandbox.allowLocalBinding` true, on macOS: listening on a port and connecting to any port on this machine.

Without them, a command on macOS cannot listen on a port or connect to a port on this machine other than the proxy's; on Linux each command has its own loopback, where it can listen and connect.

An `allowDomains` or `denyDomains` entry is a host name or `*.example.com` (every subdomain, not `example.com`), case-insensitive, with an optional `:port` that limits it to that port. IP addresses, `localhost`, a scheme or path, `*`, a wildcard over one label such as `*.com` and a name ending in a numeric label are not accepted. A listed host that resolves to a loopback, private or link-local address is refused.

With `allowDomains`, the command gets `HTTP_PROXY`, `HTTPS_PROXY`, `ALL_PROXY` and `GRPC_PROXY` pointing at the proxy, and `NO_PROXY` set to `localhost,127.0.0.1,::1`. A refused request gets 403, and the output ends with a line naming up to 20 refused hosts, `[sandbox refused network access to: example.org:443]`. Commands run `unsandboxed` or without the sandbox get none of this, and the lists have no effect.

Unix sockets (ssh-agent, Docker) stay blocked.

## Outside the sandbox

A sandboxed `Bash` takes an optional boolean `unsandboxed`; a call that sets it runs that one command outside the sandbox. It is treated as `Bash` without the sandbox, the same in both modes: [rules](permissions.md#precedence) apply, else it asks or the classifier reviews it. A [subagent](subagents.md) can use it, one whose definition pins plan mode too. Without the sandbox, or with `sandbox.allowUnsandboxed` false, the parameter is not offered.

A command you type with `!` is not a tool call and runs outside the sandbox; see [permissions](permissions.md#limitations).

## Limitations

What a sandboxed command can still do:

- It inherits Kopi's environment, including provider API keys, and can read any file outside Kopi's home and `sandbox.denyRead`.
- In execute mode it can write anything else in the start directory or an added one, so starting Kopi in a directory holding files other programs run, such as the home directory, lets commands change them. The config and hooks of repositories nested in the start directory, or of the start directory itself when it is a bare repository or a git directory, are unprotected.
- With `sandbox.network`, `sandbox.allowLocalBinding` or `sandbox.allowDomains` hosts, it reaches the network those settings allow without asking, in plan mode too.
- Listed hosts receive whatever a command sends, including inherited provider API keys. Kopi does not inspect TLS, so a listed host that fronts other sites relays to them. A host listed without a port is reachable on any port, with any protocol.
- Where `.mcp.json` is a symlink, what it resolves to when Kopi starts is protected too (when that is a directory, nothing in it is writable). Not protected: another symlink on the way, a link broken at startup, an existing hard link, and the link targets of `.mcp.json` files in other folders. A command can move a directory holding a `.mcp.json` into a write root, which then takes the [trust](trust.md#folder-trust) of its new parent. The files a `.mcp.json` server runs stay writable.
- Plan mode's read-only workspace holds only for sandboxed commands. A command that runs outside the sandbox after approval, an allow rule or the classifier's review can write anywhere you can. Sandboxed commands can still write `/tmp`, the temp directory and `sandbox.allowWrite` paths outside the workspace. Commands started in execute mode, background tasks and processes they leave running included, keep their access after a switch to plan mode. `kopi -p` runs sandboxed `Bash` without asking in plan mode.

What fails inside it:

- Tools that write outside the start and temp directories, such as Go's build cache and package-manager caches, until those paths are in `sandbox.allowWrite`.
- `git init` in the start directory, `git config` writes, `git worktree add`, commits in a linked worktree or a submodule, and commit signing through an agent socket.
- Programs that ignore the proxy variables cannot use the proxy under `sandbox.allowDomains` (Node's built-in `fetch` needs `NODE_USE_ENV_PROXY=1`). The proxy takes HTTP and `CONNECT`, not SOCKS, so `ssh` and git over ssh fail unless set up to use it. Behind a mandatory outbound proxy, listed hosts are unreachable.

### macOS

- `sandbox-exec` is deprecated by Apple. `ps`, `pgrep` and `top` do not work.
- With `sandbox.allowDomains`, a command cannot resolve names, and local services may provide a route out that bypasses the list. A command can connect to the proxy's port number on any address of this machine, and any local process can use a running command's proxy port, and a process a command leaves running keeps that port number and reaches whatever listens there later. With `sandbox.allowDomains` or `sandbox.network`, a command also reaches the system services that commands with network access get: the keychain, trust, directory and network-configuration services, system control sockets and the routing table.
- With `sandbox.allowLocalBinding`, a command reaches every service listening on this machine, on LAN, VPN and VM bridge addresses too, including other commands' proxy ports and any forwarding proxy you run there, which gets it past `sandbox.allowDomains`. A server it starts on `0.0.0.0` or a network address accepts connections from other machines, as far as the firewall lets them in. Without `sandbox.network` or `sandbox.allowLocalBinding`, a command cannot reach a server it started itself.

### Linux

- Only the `.mcp.json` of the start directory and of added directories is protected by name; a command can create or change one in any other directory.
- A denied directory reads as empty, and opening a denied file fails with "Permission denied". Every command that writes the start directory's `.git` fails (`git add`, `commit`, `checkout`, `stash`, `fetch`).
- A command is refused, and does not run unsandboxed, when a write-protected path would overlap `/proc` or `/dev`, or when a denied path passes through a symlink whose entry is in a write root, such as a symlinked `.mcp.json` or `.git`. This includes plan mode when the start directory is `/`; `/add-dir /` fails and adds nothing.
- While sandboxed commands run, an outside program that removes a protected path or renames over it, such as an editor's save, lifts the protection on that path for those commands. So can a second Kopi with a different `KOPI_HOME` in the same directory.
- 32-bit programs cannot run, and commands cannot create user namespaces: rootless containers, browsers' own sandboxes and nested bubblewrap fail. `ps`, `pgrep` and `top` see only the command's own processes.
- With `sandbox.allowDomains`, port 3128 on the command's loopback is the proxy, and the `kopi` binary must not be under Kopi's home or a `sandbox.denyRead` path; Kopi refuses to start otherwise.
- VM sockets, Unix datagram socket pairs (stream and seqpacket pairs work) and io_uring are blocked.

### Linux placeholders

While a sandboxed command runs, an empty file or directory can appear for each denied path that does not exist, in a typical repository `.mcp.json` and `HEAD`, and `.git` when the start directory has none. Kopi removes them once no sandboxed command runs, and one left behind after a crash is empty and safe to delete while no sandboxed command runs.
