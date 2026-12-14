# alm

**Permanent shell aliases you can list, disable and re-enable, with tab completion.**

[![CI](https://github.com/shivamdevs/alm/actions/workflows/ci.yml/badge.svg)](https://github.com/shivamdevs/alm/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/shivamdevs/alm)](https://github.com/shivamdevs/alm/releases)

```console
$ alm set brewup 'brew update && brew upgrade'
+ brewup → brew update && brew upgrade
$ brewup              # works immediately, and in every future shell
$ alm disable brewup  # stop aliasing, but keep it saved
$ alm ls -a
ALIAS    TYPE    STATUS     COMMAND
brewup   alias   disabled   brew update && brew upgrade
gs       alias   enabled    git status
```

It can also save **whole shell scripts** as aliases. You can run them from anywhere, and they get tab completion for their own subcommands and flags. See [Scripts](#scripts).

`alm` stores your aliases in one JSON file instead of a pile of `alias` lines in your rc file. A one-line shell hook loads them and applies every change right away, without `source ~/.zshrc`.

- **Shells:** zsh, bash, fish, PowerShell (Windows PowerShell 5.1 and PowerShell 7+)
- **OS:** macOS, Linux, Windows, FreeBSD (amd64 and arm64)
- **One static binary** with no runtime dependencies

## Install

| Platform | Command |
| --- | --- |
| macOS / Linux (Homebrew) | `brew tap shivamdevs/alm https://github.com/shivamdevs/alm && brew install alm` |
| Windows (Scoop) | `scoop bucket add alm https://github.com/shivamdevs/alm; scoop install alm` |
| macOS / Linux / FreeBSD (script) | `curl -fsSL https://raw.githubusercontent.com/shivamdevs/alm/main/install.sh \| sh` |
| Windows (script) | `irm https://raw.githubusercontent.com/shivamdevs/alm/main/install.ps1 \| iex` |
| Debian / Ubuntu | download `alm_*_amd64.deb` from [Releases](https://github.com/shivamdevs/alm/releases), then `sudo apt install ./alm_*.deb` |
| Fedora / RHEL / Alpine | `.rpm` and `.apk` packages are on [Releases](https://github.com/shivamdevs/alm/releases) |
| Go | `go install github.com/shivamdevs/alm@latest` |

## Shell setup

Add one line to your shell's startup file, then open a new shell:

| Shell | File | Line |
| --- | --- | --- |
| zsh | `~/.zshrc` (after `compinit`) | `eval "$(alm init zsh)"` |
| bash | `~/.bashrc` | `eval "$(alm init bash)"` |
| fish | `~/.config/fish/config.fish` | `alm init fish \| source` |
| PowerShell | `$PROFILE` | `alm init powershell \| Out-String \| Invoke-Expression` |

That line:

1. defines your active aliases,
2. installs tab completion for `alm` (subcommands, flags, and the right alias names for each command: `alm enable <Tab>` only offers disabled aliases), and
3. hooks `alm` so that `set` / `disable` / `enable` / `rm` / `rename` / `import` take effect in the current shell immediately.

For packaged installs, completion files are also installed system-wide. You can print them yourself with `alm completion <shell>`.

## Usage

| Command | Short forms | What it does |
| --- | --- | --- |
| `alm ls` | `list`, `l` | list active aliases as a table: ALIAS, TYPE, COMMAND (or script path), NOTE |
| `alm ls -a` | | list all aliases, including disabled ones (adds STATUS) |
| `alm ls -d` | | list disabled aliases only |
| `alm set <name> <command…>` | `add`, `a`, `s`, `i`, `new` | create or update an alias (`alm set ll='ls -la'` works too) |
| `alm set -m "note" <name> <command…>` | | attach a note, shown in `ls` |
| `alm show <name>` | `get`, `which`, `cat` | print the command behind an alias |
| `alm disable <name…>` | `d`, `off` | deactivate an alias but keep it saved |
| `alm enable <name…>` | `e`, `on` | re-activate a disabled alias |
| `alm rm <name…>` | `u`, `remove`, `unset`, `del`, `delete` | delete an alias for good |
| `alm rename <old> <new>` | `mv` | rename an alias |
| `alm script <name> [file]` | `sh`, `sc` | save a shell script as an alias (from a file, a pipe, or pasted in) |
| `alm run <name> [args…]` | `r`, `x` | run an alias or script directly |
| `alm edit <name>` | `ed` | edit an alias, or its script, in `$EDITOR` |
| `alm import [file]` | | import existing definitions: `alias \| alm import` |
| `alm export <shell\|json>` | | print active aliases as shell code, or everything as JSON |
| `alm path` | | show where the store lives |

### Listing

`alm ls` works like `docker ps` and takes the `ls` letters you already know. Combine them: `alm ls -ltrah`.

| Flag | Does |
| --- | --- |
| `-a` / `-d` | all aliases / disabled only |
| `-l` | long format: adds STATUS and UPDATED |
| `-t` | sort by last change, newest first |
| `-r` | reverse the order |
| `-h` | human-readable times (`3d ago`) |
| `-1`, `-q`, `--names` | names only |
| `--no-trunc` | don't shorten long commands and notes |
| `-f`, `--filter key=value` | `name=`, `type=alias\|script\|linked`, `status=enabled\|disabled`, `command=`, `note=` |
| `--format` | `table`, `json`, or a Go template |
| `--json` | the full stored records |

Filters match substrings, or globs when the value has `*`, `?` or `[`, ignoring case. Repeat a key to match any of its values; different keys must all match. A status filter includes disabled aliases on its own.

```sh
alm ls -f type=script                        # just script aliases
alm ls -f 'name=git*' -f note=deploy         # name starts with git AND note mentions deploy
alm ls --format '{{.Name}}: {{.Command}}'    # fields: .Name .Type .Status .Command .Note .Path .Created .Updated
alm ls --format 'table {{.Name}}\t{{.Updated}}'
alm ls --format json | jq -r .Name
```

Other flags: `import --force` / `import --disabled`.

### Moving your existing aliases in

```sh
alias | alm import            # zsh / bash: everything currently defined
alm import ~/.aliases         # or a file of `alias x='…'` lines
```

Then delete the old `alias …` lines from your rc file.

### Notes

- Quote the command once so your shell passes it through as written: `alm set gp 'git push origin "$(git branch --show-current)"'`.
- Commands run in the shell that uses them. Write PowerShell syntax for aliases you use in PowerShell. In PowerShell, extra arguments are appended to the command just like a POSIX alias, and `alm` aliases take precedence over built-in aliases such as `gc` or `ls`.
- In zsh, completion for the aliased command keeps working (`gco <Tab>` completes branches when `gco` is `git checkout`). Fish gets this through `alias --wraps`.
- `alm` warns you when a new alias shadows a program on your `PATH`.

## Scripts

Save a script once, then call it by name in any shell:

```sh
alm script deploy ./deploy.sh            # copy a file (name inferred if omitted: alm script ./deploy.sh)
alm script deploy --link ./deploy.sh     # or point at it, so edits apply immediately
pbpaste | alm script deploy              # from a pipe or redirect: alm script deploy < deploy.sh
alm script deploy                        # paste it in, finish with Ctrl-D (or -e to open $EDITOR)
alm sh ./colima.sh --as colima-power     # pick the alias name with -a/--as
alm sh colima-power -a cpw               # give an existing script a second name

deploy prod --dry-run                    # the alias runs it…
alm run deploy prod --dry-run            # …and so does alm run
```

Scripts complete their own arguments in zsh, bash, fish and PowerShell (PowerShell through `alm run`). Declare completions with `# alm:complete` comments, or let alm infer them from `case "$1" in` blocks and `getopts`. Each script also gets its own config folder, `$ALM_SCRIPT_HOME` (`~/.config/alm/<id>/`). Add `# alm:cwd: home` to a script to make that folder its working directory. A script can also change your shell's directory: write the path to `$ALM_CD_FILE` and the shell `cd`s there when the script exits.

See [examples/](examples/) for full walkthroughs (resizing the Colima VM, a Drizzle Studio that registers every database in Docker, `ff`, which finds a file by part of its name and `cd`s to it, and `serve`, which runs any project in the background on its own port) and the completion syntax.

## Use it from AI tools (MCP)

`alm mcp` serves your aliases and scripts over the [Model Context Protocol](https://modelcontextprotocol.io), so Claude Code, Claude Desktop, Cursor and other MCP clients can see what you've built and use it instead of reinventing it.

```sh
claude mcp add --scope user alm -- alm mcp      # Claude Code, every project
```

For clients configured with JSON (Claude Desktop's `claude_desktop_config.json`, Cursor's `mcp.json`, …):

```json
{ "mcpServers": { "alm": { "command": "alm", "args": ["mcp"] } } }
```

| Tool | What it does |
| --- | --- |
| `alm_list` | list aliases and scripts with their notes (same filters as `alm ls -f`) |
| `alm_show` | an alias's command, or a script's source, data folder and the subcommands it completes |
| `alm_run` | run an alias or script with arguments in a given folder; returns exit code and output |
| `alm_set`, `alm_script` | create or update an alias, or save a script |
| `alm_enable`, `alm_disable`, `alm_rename`, `alm_remove` | manage them |

`alm_run` has no terminal, so prompts fail fast instead of hanging, and it stops the whole process tree after a timeout (120 s by default). Your client asks before each tool call as usual. To limit what an AI can do, add a flag: `alm mcp --read-only` offers only `alm_list` and `alm_show`; `alm mcp --no-run` offers everything except `alm_run`.

Changes an AI makes show up in your open shells the next time you run any `alm` command there, or in a new shell.

## Siri and Shortcuts (macOS)

`alm shortcuts NAME` turns an alias into Siri shortcuts: one for the bare command and one for each command the script completes. It asks what you'll say for each, and for commands that take a value, Siri asks for it out loud.

```text
$ alm shortcuts nosleep
nosleep can do 6 things. For each, type what you'll say to Siri,
Enter for the suggestion, or - to skip it.

  nosleep on  Disable sleep
  Siri phrase [nosleep on]: Keep Mac awake

  nosleep for …  Disable sleep for a while
  takes a value: 30m 1h 2h 4h 8h
  Siri phrase [nosleep for]: Keep Mac awake for
  Have Siri ask "For how long?" each time? [Y/n, or type a fixed value]:
…
+ "Keep Mac awake" → alm run nosleep on
+ "Keep Mac awake for" → alm run nosleep for <for how long?>
```

Shortcuts then asks to add each one; click **Add Shortcut**, and "Hey Siri, keep Mac awake" runs `alm run nosleep on`. Siri reads out what the command printed (`--silent` skips that).

- `alm shortcuts NAME ARGS… -t "phrase"` makes one shortcut with fixed arguments, such as `alm shortcuts serve dev ~/code/web -y -t "Start the web app"`.
- Add `--ask "Which one?"` to have Siri ask for the last argument, such as `alm shortcuts serve stop -t "Stop a server" --ask "Which one?"`.
- Shortcuts run with the PATH of the terminal you made them in, so tools from Homebrew, bun or Docker are found.
- `-y` accepts every suggestion without asking; `-o DIR --no-open` saves the signed `.shortcut` files instead of adding them.
- The first time, turn on **Shortcuts → Settings → Advanced → Allow Running Scripts**.
- Shortcuts run without a terminal, so commands that need `sudo` or ask questions fail; give them fixed arguments, or allow the specific `sudo` command without a password.

## HTTPS names for local servers (alm proxy)

`alm proxy` gives a local server a name like `https://pr.git`, with a certificate your browser trusts. It can point at a [`serve`](examples/README.md#serve-run-projects-in-the-background-each-on-its-own-port) instance, a Docker container or a port:

```sh
alm proxy prm pr.git                       # the serve instance "prm" (the source is guessed)
alm proxy --source=docker pg pg.db         # a container; container:PORT picks one of its ports
alm proxy :5173 app.test                   # a port
alm proxy :8080 http://api.test            # plain HTTP instead of HTTPS (or --http)
alm proxy ls                               # URL  SOURCE  TARGET  NOW  STATUS
alm proxy rm app.test
alm proxy open pr.git
```

- **Links are remembered**, in `~/.config/alm/proxy/routes.json`. Each request looks up where the source is now, so a serve instance restarted on another port, or a recreated container, keeps working. While it's down the name shows a page that reloads itself when it's back. A serve link is removed with `serve rm`, or `alm proxy rm`.
- **`serve` can link as it starts**: `serve . --proxy=app.test --port=12345`. The name is kept with the instance and shown in `serve ls`.
- **Setup happens on first use.**
  - alm makes a local certificate authority and adds it to your login keychain. macOS asks for your password once.
  - Names ending in `.localhost` need nothing else. Any other made-up ending (`.git`, `.db`, `.test`) is pointed at alm's DNS (127.0.0.1:5354) in `/etc/resolver`, once per ending, after a macOS password dialog. New names in that ending then work without asking.
  - Names under real endings (`.com`, `.dev`) go in `/etc/hosts` one by one, which hides the real site on this Mac. Prefer a made-up ending.
  - The proxy runs in the background and starts at login (`~/Library/LaunchAgents/dev.alm.proxy.plist`). It listens on ports 443 and 80, accepting connections from this Mac only.
- `alm proxy setup` does all of this up front; `status`, `logs [-f]`, `restart` and `stop` manage it.
- `--host-header=target` sends `localhost:PORT` to the server instead of the name, for dev servers that only accept their own address. (Vite can also be told to allow the name, in its `server.allowedHosts` setting.)
- Firefox, Node and Bun keep their own trust lists. For Node and Bun, set `NODE_EXTRA_CA_CERTS=~/.config/alm/proxy/ca.pem`.
- Linux uses `/etc/hosts` for every name and a systemd user service. Windows isn't supported yet.

## Where data lives

| | Path |
| --- | --- |
| macOS / Linux | `$XDG_CONFIG_HOME/alm/aliases.json`, default `~/.config/alm/aliases.json` |
| Windows | `%APPDATA%\alm\aliases.json` |
| Saved scripts | `scripts/` next to the store |
| Script data | `<id>/` next to the store, passed to the script as `$ALM_SCRIPT_HOME` |
| Proxy links and certificates | `proxy/` next to the store |
| Override | `ALM_FILE=/path/to/aliases.json` |

It's plain, sorted JSON, so you can keep it in your dotfiles repo.

## Development

```sh
go test ./...                       # unit tests
go build -o bin/ . && PATH="$PWD/bin:$PATH" sh scripts/test-integration.sh   # real zsh/bash/fish
pwsh scripts/test-integration.ps1   # PowerShell
```

### Releasing

Go to **Actions → Release → Run workflow** and pick `patch`, `minor` or `major`. Pushing a `v*` tag works too. CI then:

1. builds binaries for every OS and architecture with [GoReleaser](https://goreleaser.com), along with `.deb`, `.rpm` and `.apk` packages and checksums,
2. publishes a GitHub Release, and
3. commits the updated Homebrew formula (`Formula/alm.rb`) and Scoop manifest (`bucket/alm.json`) to `main`.

## License

[MIT](LICENSE)
