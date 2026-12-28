# Writing a plugin

A plugin adds commands to alm. It is a program in any language, plus a `plugin.json` that says what it brings: commands with completions, MCP tools and background services.

Everything built into alm (aliases, scripts, `serve`, `proxy`, …) is always there. A plugin can use it, but can't replace it.

## A complete example

A folder with two files. `plugin.json`:

```json
{
  "api": 1,
  "name": "hello",
  "version": "1.0.0",
  "summary": "Say hello",
  "commands": [
    { "name": "hello", "aliases": ["hi"], "summary": "Greet someone", "complete": true }
  ],
  "tools": [
    { "name": "greet", "description": "Greet someone by name.", "access": "read",
      "inputSchema": { "type": "object", "properties": { "name": { "type": "string" } } } }
  ]
}
```

`alm-hello`, executable (`alm-hello.exe` on Windows):

```sh
#!/bin/sh
case "$1" in
  hello)      shift; echo "Hello, ${*:-you}!" ;;
  __complete) printf 'world\tEveryone\nmoon\tNobody\n' ;;
  __tool)     cat ;;   # $2 is "greet"; the arguments are JSON on stdin
esac
```

Try it from its own folder, so edits count at once:

```sh
alm plugins install ./hello --link
alm hi world
```

## plugin.json

| Field | |
| --- | --- |
| `api` | the contract version: `1` |
| `name` | lower-case letters, digits and dashes. The program is `alm-NAME` |
| `version` | like `1.2.3` |
| `summary`, `homepage` | |
| `alm` | the oldest alm it works with, like `0.10.0` |
| `os` | `darwin`, `linux`, `windows`, `freebsd`. Left out: all |
| `requires` | plugins it can't work without: `[{ "name": "base", "source": "github.com/you/alm-base", "version": "1.2.0" }]`. `version` is the oldest that will do. Without `source`, it's `github.com/phuzle/alm-NAME` |
| `enhances` | plugins it can use when they're there, in the same form, plus `why`: what the user gains. alm mentions these and never installs them |
| `commands` | `name`, `aliases`, `summary`, and `complete` if the program answers `__complete` |
| `tools` | MCP tools: `name`, `title`, `description`, `inputSchema`, `access` |
| `services` | background programs: `[{ "name": "daemon", "args": ["run-daemon"] }]` |
| `setup`, `teardown` | `true` to run `__setup` after downloading and `__teardown` before removing |

A command can't have the name of an alm command or of another plugin's. If a later alm takes the name, alm's own wins. Fields alm doesn't know are ignored.

## How alm runs the program

| Call | When |
| --- | --- |
| `alm-NAME COMMAND ARGS…` | the user ran it. `COMMAND` is the full name, even if they typed a short one. Arguments, including `--help`, the terminal and the exit code are all yours |
| `alm-NAME __complete COMMAND CURRENT PRIOR…` | Tab. Print one word per line, with an optional tab and description. `@files` and `@dirs` add those. You have 3 seconds |
| `alm-NAME __tool TOOL` | an AI client called the tool. Arguments are JSON on stdin, the answer goes to stdout. To fail, exit non-zero with the reason on stderr. It stops after 10 minutes |
| `alm-NAME ARGS…` | a service, with its `args` |
| `alm-NAME __setup`, `__teardown` | if declared. If one fails, the plugin isn't installed, or isn't removed. `__setup` also runs on updates, so make it repeatable |

Environment:

| Variable | |
| --- | --- |
| `ALM_PLUGIN_HOME` | your folder for config and state. It survives updates and removal |
| `ALM_PLUGIN_DIR` | your program's files. Read only: an update replaces them |
| `ALM_BIN`, `ALM_VERSION` | the alm that started you |
| `ALM_PLUGIN_NAME`, `ALM_PLUGIN_API` | |
| `ALM_CD_FILE` | when set, write a folder's path here to move the user's shell there (zsh, bash, fish) |

**To use alm or another plugin, run it:** `"$ALM_BIN" serve ls -a --json`, `"$ALM_BIN" proxy :5173 app.localhost`. To set several links at once, use [`"$ALM_BIN" proxy apply`](../README.md#groups-several-links-in-one-step). Don't edit files that belong to alm or to another plugin: their format can change, and commands wait for each other where edits would collide.

For users, `ls` shows only what's active, unless they add `-a`. When a plugin runs `ls --json`, it gets everything either way, so plugins written for an older alm keep working.

**Take the same options as alm** in your own commands, so people don't have to learn yours: [`-a`, `-f`, `--format`, `--json` and `-q` for `ls`](../README.md#listing), and [`-q`, `-y`, `logs -f`](../README.md#options-that-work-everywhere).

### MCP tools

A tool appears as `alm_PLUGIN_TOOL`. `access` says what it does: `read` only looks, `write` changes things alm keeps, `run` runs code or anything else. `alm mcp --read-only` leaves only `read`, and `--no-run` leaves out `run`. A tool that doesn't say counts as `run`.

### Services

alm starts a service when the plugin is installed or enabled, and at login, and restarts it if it stops. It uses launchd on macOS and a systemd user service on Linux. Output goes to `logs/SERVICE.log` in the plugin's folder. Windows isn't supported yet; there, `alm plugins service PLUGIN SERVICE` runs it in the foreground.

## Publishing

`alm plugins install github.com/YOU/REPO` takes the latest GitHub release, or `@TAG` for one release. The release needs:

- `REPO_OS_ARCH.tar.gz` or `.zip` for each system, like `alm-hello_darwin_arm64.tar.gz`, with `plugin.json` and the program at the top level. Other files are fine; links aren't.
- `checksums.txt` with their SHA-256 sums.

These are GoReleaser's defaults with this archive name:

```yaml
archives:
  - name_template: "{{ .ProjectName }}_{{ .Os }}_{{ .Arch }}"
    files: [plugin.json]
```

The checksum catches a damaged download. It doesn't prove who made the release, so alm shows the address and asks before installing from anyone but phuzle.
