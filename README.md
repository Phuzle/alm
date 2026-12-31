<img src="assets/icon.svg" width="80" height="80" alt="">

# alm

**Permanent shell aliases you can list, disable and re-enable, with tab completion.**

[![CI](https://github.com/phuzle/alm/actions/workflows/ci.yml/badge.svg)](https://github.com/phuzle/alm/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/phuzle/alm)](https://github.com/phuzle/alm/releases)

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
| macOS / Linux (Homebrew) | `brew install phuzle/tap/alm` |
| Windows (Scoop) | `scoop bucket add alm https://github.com/phuzle/alm; scoop install alm` |
| macOS / Linux / FreeBSD (script) | `curl -fsSL https://raw.githubusercontent.com/phuzle/alm/main/install.sh \| sh` |
| Windows (script) | `irm https://raw.githubusercontent.com/phuzle/alm/main/install.ps1 \| iex` |
| Debian / Ubuntu | download `alm_*_amd64.deb` from [Releases](https://github.com/phuzle/alm/releases), then `sudo apt install ./alm_*.deb` |
| Fedora / RHEL / Alpine | `.rpm` and `.apk` packages are on [Releases](https://github.com/phuzle/alm/releases) |
| Go | `go install github.com/phuzle/alm@latest` |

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

Every list works the same way: `alm ls`, `alm serve ls`, `alm proxy ls`, `alm plugins ls` and `alm install ls`. A plain `ls` shows what's active, and says how many it left out; `-a` shows everything.

| List | Active means |
| --- | --- |
| `alm ls` | enabled |
| `alm serve ls` | running or starting |
| `alm proxy ls` | its server answers now (a link counts when one of its rules does) |
| `alm plugins ls` | on, including broken ones |
| `alm install ls` | made for this system |

| Flag | Does |
| --- | --- |
| `-a`, `--all` | everything |
| `-d`, `--inactive` | only the rest: disabled, stopped, not up, off |
| `-f`, `--filter key=value` | any column, like `name=`, `status=` or `source=`; a word alone matches the name |
| `--format` | `table`, `json` (one object per line), or a Go template |
| `--json` | one JSON array, with every detail |
| `-q`, `-1`, `--names` | names only |
| `-l`, `--long` | more columns |
| `-t` / `-r` | newest first (last change, start or use) / reverse the order |
| `-h` | human-readable times (`3d ago`) |
| `--no-trunc` | don't shorten long values |

Letters combine: `alm ls -ltrah`. `alm serve ls --help` shows that list's filters and fields, and so on for the others. Filters match substrings, or globs when the value has `*`, `?` or `[`, ignoring case. Repeat a key to match any of its values; different keys must all match. A status filter looks at everything, as if with `-a`.

```sh
alm ls -f type=script                        # just script aliases
alm ls -f 'name=git*' -f note=deploy         # name starts with git AND note mentions deploy
alm ls --format '{{.Name}}: {{.Command}}'
alm serve ls -f status=stopped -q            # names of the stopped servers
alm serve ls --format 'table {{.Name}}\t{{.Port}}\t{{.Dir}}'
alm proxy ls -a --json | jq -r '.[].host'    # every link, up or not
```

### Options that work everywhere

- `-q`, `--quiet` prints only errors, and `-y`, `--yes` answers yes, for every command that changes something.
- `alm serve logs` and `alm proxy logs` take `-f` (follow) and `-n LINES`.
- `alm serve stop`, `restart` and `rm` take several names. `stop` and `restart` also take `--all`.
- Subcommands have the same other names everywhere: `list` for `ls`, `remove` or `delete` for `rm`, `log` for `logs`, `upgrade` or `pull` for `update`.
- `--name VALUE` and `--name=VALUE` are the same, short flags combine, and an option a command doesn't have is an error.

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

### Install the examples

`alm install` downloads the [examples](examples/) from this repo's `main` branch and lists them. Pick some with ↑/↓ and space, then press enter: each one is saved as a script alias, and any setup step it has runs (for `copypath`, adding the Finder Quick Action).

```sh
alm install                    # pick from the list (enter alone takes the highlighted one)
alm install ff dbstudio        # or name them; this also works without a terminal
alm install ls             # what's there, and what you already have
alm install colima --as cpw    # save one under another name
alm install --all --no-setup   # everything for this OS, without the setup steps
```

The list marks examples you have already (`installed`), ones that changed since you saved them (`update`), and ones for another OS, which can't be picked. Installing again replaces your copy with the latest one. `--ref v0.8.0` fetches a tag or branch instead of `main`, and `--from ./examples` reads a local folder.

See [examples/](examples/) for full walkthroughs (resizing the Colima VM, a Drizzle Studio that registers every database in Docker, `ff`, which finds a file by part of its name and `cd`s to it, `copypath`, which copies a Finder selection's path from the right-click menu, and the completion syntax.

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

`alm_run` has no terminal, so prompts fail fast instead of hanging, and it stops the whole process tree after a timeout (120 s by default). Your client asks before each tool call as usual. To limit what an AI can do, add a flag: `alm mcp --read-only` offers only the tools that read (`alm_list`, `alm_show`, `alm_serve_list`, `alm_proxy_list`); `alm mcp --no-run` offers everything except `alm_run` and `alm_serve_start`, the two that run code.

Besides your aliases, it offers `alm_serve_list`, `alm_serve_start` and `alm_serve_stop`, so an agent can start a folder or a GitHub repo on its own port and tell you the URL, and the `alm_proxy_*` tools.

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

## Run projects and git repos (alm serve)

`alm serve` runs a project, a plain folder or a git repo in the background, each on its own port, and keeps track of them:

```sh
alm serve                          # work out how to run this folder; asks when there's a choice
alm serve dev ~/code/web           # the dev server        → http://localhost:42000
alm serve build ~/code/api         # build, then start     → http://localhost:42001
alm serve github.com/org/app       # clone it, install its packages, run it
alm serve github.com/org/app@feat/login        # a branch, alongside the first, on its own port
alm serve github.com/org/app@v1.4.0            # a tag (or @3f2a9c1, a commit)
alm serve github.com/org/app@release:latest    # the newest GitHub release
alm serve https://github.com/org/app/pull/123  # a pull request (or --pr 123)
alm serve https://github.com/org/mono/tree/main/apps/web   # one folder of a monorepo (or --subdir)
alm serve . --proxy=app.test       # also at https://app.test (alm proxy); follows new ports
alm serve ls                       # the running ones (-a: also stopped)
alm serve logs web -f              # follow its output
alm serve pull app                 # newest commit of its branch; reinstall if needed; restart
alm serve cd app                   # go to its folder (the checkout, for a repo)
alm serve stop                     # what was started from here (stop NAME|PORT, stop --all)
alm serve rm app --purge           # forget it and delete its checkout
```

**How it runs things.** It reads the folder to see what it can run:

| Folder has | Modes |
| --- | --- |
| `package.json` | `dev`, `start`, `build` (build then start), `preview` (build then preview), using bun, pnpm, yarn or npm per the lockfile |
| `go.mod` | `dev` (`go run .`, or `air` with `.air.toml`), `build` (build, then run the binary) |
| `manage.py`, FastAPI, Flask, Streamlit, `main.py`/`app.py` | `dev` (and `start` for FastAPI), through `uv run` when the project uses uv |
| `Cargo.toml`, `deno.json`, Rails/Rack, Laravel or PHP, a `Makefile` with `dev:`/`serve:`, a `Procfile` | `dev` (or `start` for a Procfile `web:` line) |
| `compose.yaml` | `compose`: `docker compose up`, with every published port moved to a free one on 127.0.0.1 |
| `Dockerfile` | `docker`: build it, run it with its `EXPOSE`d port on the server's port |
| `dist/`, `build/`, `out/` with an `index.html`, or nothing else | `static` (`bunx serve`, else `npx serve`, else Python) |

- `alm serve detect` shows what each mode would run, without starting anything.
- When there's a choice, it asks once and remembers your answer for that folder. `-y` skips the question and takes the first option whose tools are installed.
- If a tool is missing, it says how to install it; alm never installs a language itself.

**Ports.**
- Each server gets the first free port from 42000 (set `SERVE_PORT_BASE` to start elsewhere).
- The port is passed as `$PORT`, plus a flag for tools that ignore it: `--port` for vite, astro, nuxt, angular and wrangler, `-p` for next, `-l` for serve. A server that picks its own port anyway is found by the port it really listens on.
- A port given with `-p` is remembered for that folder and mode. A restarted server keeps its port.
- Two branches of one repo each get their own port. So do two copies of one compose stack: their databases' ports move too.
- A server that hard-codes a port and finds it taken stops with a message naming the server that holds it.

**Repos.**
- Each repo is cloned once, to `~/.local/share/alm/serve/src`. Every branch, tag or pull request you run gets its own checkout, with its own packages.
- Addresses can be `github.com/…`, `https://…`, `git@host:org/repo`, `file://…`, on GitHub, GitLab, Codeberg or any other git host. Private repos use your git credentials (`gh auth setup-git` for GitHub).
- On a repo's first run, alm shows the ref, the install command and the run command, and asks before running anything; `-y` goes ahead without asking.
- Packages are installed on the first run and whenever a lockfile changes. `--no-install` skips this; `--install` does it for a plain folder too.
- A `.env.example` is copied to `.env` when there's no `.env`. `-e KEY=VALUE` and `--env-file FILE` are remembered for that server.
- `alm serve pull NAME` moves a branch or `release:latest` checkout forward and restarts it. Tags and commits stay pinned; `--ref` switches to another.
- Starting another ref under the same `--name` reuses that checkout, and its `.env`, also after `alm serve rm`. If you changed or committed files there, or it belongs to another repo, alm stops and says so; `--force` drops them.
- `--sandbox` runs code you haven't read in a container (Docker): only its folder is mounted, and only its port is published.

**Managing servers.**
- Servers run in a process group of their own, so `stop` takes down the whole tree, and they keep running after you close the terminal.
- Starting the same folder and mode twice points you at the running one; `--dup` starts another copy.
- State and logs live in `~/.config/alm/serve`.
- `alm serve` runs servers on macOS and Linux; on Windows only `alm serve detect` works so far.
- If you used the old `serve.sh` example script, your `serve` alias now runs `alm serve`. Running servers carry on.

## HTTPS names for local servers (alm proxy)

`alm proxy` gives a local server a name like `https://pr.git`, with a certificate your browser trusts. It can point at an [`alm serve`](#run-projects-and-git-repos-alm-serve) server, a Docker container or a port:

```sh
alm proxy prm pr.git                       # the serve instance "prm" (the source is guessed)
alm proxy --source=docker pg pg.db         # a container; container:PORT picks one of its ports
alm proxy :5173 app.test                   # a port
alm proxy :8080 http://api.test            # plain HTTP instead of HTTPS (or --http)
alm proxy ls                               # the links that are up (-a: every link)
alm proxy rm app.test
alm proxy open pr.git
```

- **Links are remembered**, in `~/.config/alm/proxy/routes.json`. Each request looks up where the source is now, so a serve instance restarted on another port, or a recreated container, keeps working. While it's down the name shows a page that reloads itself when it's back. A serve link is removed with `alm serve rm`, or `alm proxy rm`.
- **`alm serve` can link as it starts**: `alm serve . --proxy=app.test --port=12345`. The name is kept with the server and shown in `alm serve ls`.
- **One name can lead to several servers**: see [Rules](#rules-one-name-several-servers) and [Groups](#groups-several-links-in-one-step).
- **Setup happens on first use.**
  - alm makes a local certificate authority and adds it to your login keychain. macOS asks for your password once.
  - Names ending in `.localhost` need nothing else. Any other made-up ending (`.git`, `.db`, `.test`) is pointed at alm's DNS (127.0.0.1:5354) in `/etc/resolver`, once per ending, after a macOS password dialog. New names in that ending then work without asking.
  - Names under real endings (`.com`, `.dev`) go in `/etc/hosts` one by one, which hides the real site on this Mac. Prefer a made-up ending.
  - The proxy runs in the background and starts at login (`~/Library/LaunchAgents/dev.alm.proxy.plist`). It listens on ports 443 and 80, accepting connections from this Mac only.
- `alm proxy setup` does all of this up front; `status`, `logs [-f]`, `restart` and `stop` manage it.
- `--host-header=target` sends `localhost:PORT` to the server instead of the name, for dev servers that only accept their own address. (Vite can also be told to allow the name, in its `server.allowedHosts` setting.)
- Firefox, Node and Bun keep their own trust lists. For Node and Bun, set `NODE_EXTRA_CA_CERTS=~/.config/alm/proxy/ca.pem`.
- Linux uses `/etc/hosts` for every name and a systemd user service. Windows isn't supported yet.
- Browsers get HTTP/2 on `https://` links, so a page can keep many live streams open at once. Your server still gets HTTP/1.1. Event streams and other streamed answers arrive as they are sent, and WebSockets work.
- gRPC works on `https://` links, streaming included. Link the port as usual, and have the client use TLS on port 443 and trust alm's certificate (`alm proxy status` shows the file). The proxy speaks gRPC to your server without TLS.
- After you upgrade alm, the proxy switches to the new version by itself, within about a minute, once no request is open. An open live-reload connection can hold it back for up to 12 hours. `alm proxy status` shows the version that is running, and `alm proxy restart` switches at once. Two cases need that command: a proxy from 0.11.0 or older, and Linux, where a new file first needs permission for ports 80 and 443.

### Rules: one name, several servers

A link has a default server. A rule sends some of its requests to another one:

```sh
alm proxy web shop.localhost                                  # the default
alm proxy payments shop.localhost/api/pay                     # by path: /api/pay and everything under it
alm proxy web-b shop.localhost --if-header 'X-Preview: b'     # by header
alm proxy web-b shop.localhost --if-cookie preview=b          # by cookie
alm proxy rm shop.localhost/api/pay                           # that rule only
```

- Conditions can be combined, and all of them must match. Values must match exactly.
- When several rules match, the longest path wins, then one with a header, then one with a cookie.
- The server gets the full path and the header. WebSockets follow the same rules.
- If a rule's server is down, the request fails with a page that names it. It never falls back to the default.
- Pages on one name share cookies and storage, whichever server answers. To keep logins apart, use separate names.

`alm proxy match` says where a request would go, and why, without sending it:

```sh
alm proxy match https://shop.localhost/api/pay -H 'X-Preview: b' --cookie preview=b
```

- It uses the proxy's own matching. A port in the URL is ignored, and the server isn't contacted.
- `--json` prints these fields:

| Field | Value |
| --- | --- |
| `link` | the link for the hostname, or `null` |
| `rule` | the rule that applies, or `null` for the link's default. Written as in `alm proxy ls --json` |
| `skipped` | the link's other rules. `reason` is `path`, `header` or `cookie` for the first condition that isn't met, or `outranked` when a more specific rule won; `why` says it in words |
| `upstream` | the `source` and `target` the request goes to, the `container` for Docker, and `addr`, the address it has now |
| `redirect` | the https address, when an `http://` request is sent there first. The other fields are for the request after that |
| `reason`, `error` | why nothing serves it: `no-link`, `gone` or `down` (it has no address now) |

- It exits with 1 when nothing serves the request; the JSON is printed all the same.

### Groups: several links in one step

`alm proxy apply NAME` makes a group exactly the list on stdin. It adds, changes and removes what is needed in one save, and a mistake in the list changes nothing.

```sh
alm proxy apply shop <<'EOF'
{ "links": [
  { "host": "shop.localhost", "source": "docker", "target": "shop-web-1:8080" },
  { "host": "shop.localhost", "path": "/api", "source": "serve", "target": "api" },
  { "host": "shop.localhost", "header": { "name": "X-Preview", "value": "b" }, "source": "port", "target": "5173" }
] }
EOF
alm proxy ls -a --group shop       # only this group (add --json for scripts)
alm proxy rm --group shop
```

- An entry without `path`, `header` or `cookie` is the link itself. It can also have `"http": true`, and any entry can have `"hostHeader": "target"`.
- A link that was made by hand or belongs to another group is refused. `--take=HOSTNAME` moves it to this group.
- A group can add rules to someone else's link. They go when that link is removed.

### When a link was last used

`alm proxy ls` has a `USED` column, and `alm proxy ls -a --json` gives each link and each rule these fields:

| Field | Value |
| --- | --- |
| `lastRequest` | when its server last answered a request, or a connection to it ended. Missing if that hasn't happened |
| `openConnections` | requests and WebSockets that are open now |
| `trackedSince` | when alm started counting for this link and target |

- To see how long a link has been idle: if `openConnections` is 0, count from the later of `lastRequest` and `trackedSince`.
- All three are missing when it isn't known: the proxy isn't running, is older than 0.13.0, or the link is a few seconds old.
- Times can be 10 seconds behind. They survive a restart of the proxy. Pointing a link at another target starts it afresh.
- Requests that no server answered don't count. Neither does traffic that doesn't go through the proxy, such as one container calling another.
- alm saves only these times and counts, in `~/.config/alm/proxy/activity.json`. It keeps no log of the pages you visit.

### Headers your server gets

| Header | Value |
| --- | --- |
| `Host` | the name in the address bar, or `localhost:PORT` with `--host-header=target` |
| `X-Forwarded-Host` | the name in the address bar |
| `X-Forwarded-Proto` | `https` or `http`, as the browser used |
| `X-Forwarded-For` | the caller's address, normally `127.0.0.1` |

The proxy sets the last three itself. A client's own values, and its `X-Forwarded-Port` and `Forwarded`, never reach your server. With Keycloak, use `KC_PROXY_HEADERS=xforwarded`.

## Plugins

Plugins add commands to alm. Each one is a program of its own, with its own completions, AI tools and background services.

```sh
alm plugins install NAME                  # by phuzle, from github.com/phuzle/alm-NAME
alm plugins install github.com/ORG/REPO   # anyone's; add @v1.2.0 for one release
alm plugins ls                     # the ones that are on (-a: all)
alm plugins update                        # all of them, or name some
alm plugins disable NAME                  # off, but still installed (enable turns it on)
alm plugins rm NAME                       # its data stays, unless you add --purge
```

- If a plugin needs another one, alm shows it and installs both after a yes (or `--yes`). `--no-deps` fails instead. Optional extras are only mentioned.
- Plugins run with your permissions, so install ones you trust.
- To write one, see [docs/plugins.md](docs/plugins.md).

## Where data lives

| | Path |
| --- | --- |
| macOS / Linux | `$XDG_CONFIG_HOME/alm/aliases.json`, default `~/.config/alm/aliases.json` |
| Windows | `%APPDATA%\alm\aliases.json` |
| Saved scripts | `scripts/` next to the store |
| Script data | `<id>/` next to the store, passed to the script as `$ALM_SCRIPT_HOME` |
| Proxy links and certificates | `proxy/` next to the store |
| Plugins and their data | `plugins/` next to the store |
| Servers (`alm serve`): state and logs | `serve/` next to the store |
| Repo clones and checkouts | `$XDG_DATA_HOME/alm/serve`, default `~/.local/share/alm/serve` |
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
3. commits the updated Homebrew formula (`Formula/alm.rb`) and Scoop manifest (`bucket/alm.json`) to `main`, and
4. publishes the formula to [phuzle/homebrew-tap](https://github.com/phuzle/homebrew-tap) (needs the `TAP_DEPLOY_KEY` secret).

## License

[MIT](LICENSE)
