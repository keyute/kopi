# Skills

A skill is a directory with a `SKILL.md`. Its frontmatter has `name` (default: the directory name), `description` (required) and `disable-model-invocation`; other fields, `allowed-tools` included, are ignored. A top-level `.md` file with a description in a skills directory loads as a skill too, and nothing below a directory with a `SKILL.md` is searched.

## Loading

Skills load once at startup, from these places; the first definition of a name wins:

1. A trusted folder's `.agents/skills`, closest first, from the start directory up to the one holding `.git` (the start directory alone when none does).
2. `$KOPI_HOME/skills`.
3. `~/.agents/skills`.

A project's skills load only in a [trusted folder](trust.md#folder-trust) (or pass `--trust`). Starting in the home directory does not count `~/.agents/skills` as a project's. Loading problems are reported at startup.

## Using a skill

Type `/skill:<name>` (see [`skills.prefix`](configuration.md#skillsprefix)) anywhere in the prompt, as a whole word. The message is sent as typed and each skill named loads once with it; `//` at the start escapes it.

The model can load a skill itself with the `Skill` tool. It returns a skill's instructions, or with `file` one of its files, read as `Read` does (images included). Its description lists the skills without `disable-model-invocation`. It only reads, so it works in plan mode and is allowed by default, and it is present only when a skill is loaded. [Rules](permissions.md#rules-per-tool) match the skill's directory or the file read; a bare `Skill` in `deny` removes it.

## What a skill can reach

- `Skill` refuses a file in Kopi's home outside `skills/` and a file outside the directory the skill was loaded from. `Read`, `Glob`, `Grep` and `LS` cannot reach a skill's files outside the start directory, but `Skill`'s `file` can. A hard link into Kopi's home is readable through `Skill`, as through `Read`.
- Sandboxed `Bash` cannot read `$KOPI_HOME/skills`, so scripts bundled there do not run; those in `~/.agents/skills` and project skills do.
- The model can write a trusted folder's `.agents/skills`, like its instruction files.
