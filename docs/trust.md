# Trust and instructions

## Home AGENTS.md

`AGENTS.md` in Kopi's home joins the system prompt in every folder, trusted or not.

## Project instruction files

A trusted folder's instruction files join the system prompt after the home's `AGENTS.md`. Kopi takes one file per directory, outermost first, from the directory holding `.git` (a directory or a file) down to the start directory; the start directory alone when none holds `.git`. A directory's file is `AGENTS.md`, else the first [`instructionFallbacks`](configuration.md#instructionfallbacks) name present. Symlinks are followed. Files are read at startup (an [added directory's](#added-directories) when added), with no size limit.

### Nested instruction files

When the agent reads or edits a file in a trusted folder, Kopi also loads the instruction files in the folders between the start directory (or a trusted added directory) and that file, once per session. The row shows `· loaded <path>`. `Grep`, `Glob`, `LS` and `Bash` do not load them. A file is never loaded from a folder you marked untrusted, when it links outside the trusted folder, or when a deny or ask rule or Kopi's home would stop a `Read` of it. A subagent with `instructions: false` gets none.

## Folder trust

Trust gates three things a folder can add:

- `.mcp.json` servers ([MCP](mcp.md#mcpjson))
- project instruction files ([above](#project-instruction-files))
- project skills ([skills](skills.md))

The fullscreen interface asks before the session opens when you have not decided about the folder, even when it has none of them. The dialog lists what the folder has and says that trusting also covers the instruction files in its subfolders and anything the folder adds later. The answers are:

- `Yes, trust this folder`
- `Yes, for this run only`: trusts it for that run only and saves nothing, like `--trust` (not offered in your home directory or the root)
- `No, don't trust`

The first and last answers are saved in `trust.json` and cover the folders below; the closest saved folder decides. In your home directory or the root every answer holds for this run only, so each start there asks. Cancelling saves nothing and skips all three for this run. To change a saved answer, remove the folder's entry from `trust.json`.

- Print mode never asks. In an undecided folder it skips the three and warns on stderr when the folder has any of them.
- `kopi --trust` trusts the start directory for that run only, in either interface: its servers, instruction files and skills load, and nothing is asked or saved. A saved `untrusted` for the folder or a folder above it fails the start.
- A `.mcp.json` changed outside Kopi, such as by `git pull` or an editor, starts its servers without asking again.

## Added directories

A folder added with [`/add-dir` or `--add-dir`](usage.md#add-dir-and-remove-dir) follows the same saved decisions. A folder a saved decision covers is added without a question: trusted, its instruction files go to the model; untrusted, it has file access only.

Any other folder asks first in the fullscreen interface (for your home directory or the root, the answer holds for this run only). The dialog lists its instruction files and, when the answer is saved, the servers and skill folders it would cover whenever Kopi starts there:

- `Yes, and trust this folder` adds it with its instruction files and saves it as trusted.
- `Yes, but don't trust it` adds it with file access only and saves it as not trusted.
- `No, don't add` and Esc add nothing and save nothing.

Print mode never asks: it adds an undecided folder with file access only and saves nothing. Instruction files of a trusted added directory reach the model in a message, not the system prompt. `/remove-dir` keeps the saved decision, so adding the folder again asks nothing (unless it is your home directory or the root), and it does not take back instruction files already sent.
