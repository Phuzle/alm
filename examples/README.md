# Examples

Each example is a plain shell script you can save as an alias with `alm script`. Each one comes with its own tab completions.

| Example | What it does |
| --- | --- |
| [`colima/colima.sh`](colima/colima.sh) | Resize the [Colima](https://github.com/abiosoft/colima) VM's CPUs, memory and disk, with a saved base config you can reset to |
| [`dbstudio/dbstudio.sh`](dbstudio/dbstudio.sh) | Run [Drizzle Gateway](https://orm.drizzle.team/drizzle-studio/overview) at `https://studio.db` and add every Postgres/MySQL database in your Docker containers to it automatically |
| [`ff/ff.sh`](ff/ff.sh) | Find a file or folder by part of its name, then `cd` to it, print its full path, or open it |
| [`serve/serve.sh`](serve/serve.sh) | Run any project (bun/npm/pnpm/yarn, Go, Python, Rust, Deno, a Makefile) or a plain folder in the background on its own port, and list, stop, restart and tail them |
| [`code-review/code-review.sh`](code-review/code-review.sh) | A local AI pull-request reviewer with a web UI at `http://review.localhost:4985`: reads PRs with your own `gh` login and posts comment-only reviews that say an AI wrote them |

## Colima: resize the VM, then reset it

Save the script under whatever name you like. Here it's `colima-power`, which avoids shadowing the real `colima` command:

```sh
alm script examples/colima/colima.sh --as colima-power
# + colima-power → script ~/.config/alm/scripts/colima-power.sh (150 lines)
#   completions: 25 words, 9 flags, 2 nested — from # alm:complete lines
```

Then use it like any other command:

```sh
colima-power default -m=10 -d=100 -v=4   # save the base config: 10 GiB memory, 100 GiB disk, 4 CPUs
colima-power set -m=5                    # resize now (restarts the VM); the base config is unchanged
colima-power reset                       # back to the base config
colima-power                             # show current resources vs the base config
colima-power set -m=16 --dry-run         # print the colima commands instead of running them
```

`alm run colima-power …` does exactly the same thing, so you can use it from scripts or without the shell hook.

Tab completion works on the alias itself and through `alm run`:

```text
colima-power <Tab>         status  default  set  reset
colima-power set -<Tab>    -m=  -d=  -v=  --profile=  --dry-run  --help
colima-power set -m=<Tab>  -m=2  -m=4  -m=6  -m=8  -m=10 …
colima-power --profile=<Tab>   (your Colima profiles, read live from `colima list`)
```

To give the script a second name, use `alm sh colima-power -a cpw`. Both names run the same script, share its completions and share its config folder.

### Where the base config lives

alm gives every script its own folder and passes its path to the script as `$ALM_SCRIPT_HOME`:

```text
~/.config/alm/colima-power/default.conf
```

The script stores its config there:

```sh
CONF_DIR="${ALM_SCRIPT_HOME:-${XDG_CONFIG_HOME:-$HOME/.config}/colima-power}"
```

The folder keeps its name when you rename the alias. It also stays when you remove the alias. `alm show --home colima-power` prints the path.

## dbstudio: one Drizzle Studio for every database in Docker

[Drizzle Gateway](https://orm.drizzle.team/drizzle-studio/overview) is a self-hosted Drizzle Studio that can hold many database connections. This script runs it in Docker, serves it at `https://studio.db` through [`alm proxy`](../README.md#https-names-for-local-servers-alm-proxy) (or `http://localhost:4983` without it), and fills it in for you. It needs Docker and `curl`; `jq` runs inside the watcher container.

```sh
alm script examples/dbstudio/dbstudio.sh
dbstudio            # start the gateway and the watcher, and link studio.db
dbstudio open       # https://studio.db (or http://localhost:4983)
```

It starts two containers, both with `--restart unless-stopped`:

| Container | Does |
| --- | --- |
| `dbstudio-gateway` | Drizzle Gateway. Connections are kept in the `dbstudio-data` volume. |
| `dbstudio-watch` | Watches Docker events and links database containers as they start. |

**Linking a container** attaches it to the `dbstudio` network and adds one gateway connection per database inside it, named `container/database`. The user and password come from the container's own environment (`POSTGRES_*`, `MYSQL_*`, `MARIADB_*`, including `*_PASSWORD_FILE` secrets), so you never type them. Your Compose networks aren't touched, so `docker compose down` keeps working.

```sh
dbstudio dbs                      # database containers and their registered databases
dbstudio join shop-db-1           # link a container now (and remember it), e.g. an image it doesn't recognise
dbstudio join shop_default        # link every database on a network
dbstudio join --all               # link every running database container
dbstudio join shop-db-1           # again, to pick up databases created since
dbstudio leave shop-db-1          # unlink and forget it
dbstudio auto off                 # stop linking automatically; only joined names are linked
dbstudio --host=db.localhost      # serve on another name
```

Databases running on your Mac rather than in Docker are reachable from the gateway as `host.docker.internal:<port>`; add those in the UI.

The gateway API is left without a passcode so the watcher can register connections; it only listens on `127.0.0.1`. If you set a passcode in the UI, automatic registration stops.

## code-review: an AI pull-request reviewer in one script

A whole web app in one shell script: it embeds a Dockerfile, a small Python server and the page, and runs them in a container at `http://review.localhost:4985`. It needs Docker, a signed-in `gh`, and an Anthropic or OpenAI-compatible API key.

```sh
alm script examples/code-review/code-review.sh
code-review key        # paste an Anthropic API key (typed hidden), or add one in the UI
code-review            # build and start the container, then open the UI
code-review down       # stop it; settings and past reviews are kept
```

Pick a PR from the lists (review requested, yours, involved) or paste a link, click **Review**, then untick or edit findings and click **Post**. It reads PRs through your own `gh` login, so it works where an org blocks third-party apps. Every posted review is a plain comment review whose first line says an AI agent wrote it; it never approves or requests changes.

Settings, keys and past reviews live in `~/.config/alm/code-review` (the key file is readable only by you). The server only answers requests addressed to `review.localhost`, `localhost` or `127.0.0.1`.

For workspaces, GitLab, local git, GitHub Apps and bundled reviews, see [corev](https://github.com/shivamdevs/corev), which grew out of this script.

## ff: find a file or folder, then go to it

For when you know a file is called something like `bbb.zip` but not that it lives in `~/aaaaaaaa/vvvvvvvvvv/ooooooo/aaaa/bbbbbbbb/cccccccc/ddddddd/`:

```sh
alm script examples/ff/ff.sh
alm set cdf "alm run ff cd"     # optional: cdf bbb.zip
```

```sh
ff bbb.zip              # list matches, best first (exact name, then prefix, then shorter paths)
ff cd bbb.zip           # cd to the file's folder (or into a folder)
ff path bbb.zip         # print the full path; -c also copies it
ff open bbb.zip         # open it; -r shows it in Finder instead
ff edit notes.md        # open it in $VISUAL / $EDITOR
ff cd ddd bbb           # several words: the last matches the name, the others anywhere in the path
ff -d cccc              # folders only (-f: files only)
ff '*.zip' --in ~/Downloads
```

With several matches it asks which one, with [fzf](https://github.com/junegunn/fzf) when it is installed and a numbered menu otherwise; `--first` takes the best match. On macOS it asks Spotlight first, which is instant, and falls back to `find` for anything Spotlight doesn't index, such as hidden folders. It skips `node_modules`, `.git`, `Library` and caches unless you pass `--all`.

`ff cd` moves your shell, which a script normally can't do. It writes the folder to `$ALM_CD_FILE`, and alm's shell integration changes directory once the script exits (see below). `cd "$(ff path bbb.zip)"` works anywhere.

## serve: run projects in the background, each on its own port

```sh
alm script examples/serve/serve.sh
```

```sh
serve                     # work out how to run this folder; asks when there's a choice
serve dev ~/code/web      # the dev server        → http://localhost:42000
serve build ~/code/api    # build, then start     → http://localhost:42001
serve dev ~/code/web -p 45000   # this port, and from now on whenever this folder runs in dev mode
serve dev ~/code/web --dup      # a second copy alongside the first
serve static ./dist       # just the files (bunx serve)
serve run -- python3 -m http.server '$PORT'   # anything else; $PORT holds the port
serve ls                  # NAME  URL  STATUS  UPTIME  MODE  FOLDER  COMMAND
serve logs web -f         # follow its output
serve restart web         # same command, same port
serve stop                # stop what was started from this folder (stop NAME|PORT, stop --all)
serve . --proxy=app.test  # also at https://app.test (alm proxy); remembered, follows new ports
```

It reads the folder to see what it can run:

| Folder has | Modes |
| --- | --- |
| `package.json` | `dev`, `start`, `build` (build then start), `preview` (build then preview), using bun, pnpm, yarn or npm per the lockfile |
| `go.mod` | `dev` (`go run .`, or `air` with `.air.toml`), `build` (build, then run the binary) |
| `manage.py`, FastAPI, Flask, Streamlit, `main.py`/`app.py` | `dev` (and `start` for FastAPI), through `uv run` when the project uses uv |
| `Cargo.toml`, `deno.json`, a `Makefile` with `dev:`/`serve:` | `dev` (and `build` for Cargo) |
| `dist/`, `build/`, `out/` with an `index.html`, or nothing else | `static` (`bunx serve`, else `npx serve`, else Python) |

`serve detect` shows what each mode would run without starting anything. When there's a choice, it asks once and remembers your answer as the default for that folder; `-y` skips the question.

Each server gets the first free port from 42000, so it stays clear of the usual 3000/5173/8080 (set `SERVE_PORT_BASE` to start elsewhere). A port you give with `-p` is remembered for that folder and mode, and used again next time when it is free; a restarted server keeps its port too. The port is passed as `$PORT` and, for tools that ignore it, as a flag: `--port` for vite, astro, nuxt, angular and wrangler, `-p` for next, `-l` for serve. A server that picks its own port anyway is found by the port it really listens on. Servers run in their own process group, so `stop` takes down the whole tree (`go run`'s child binary, a dev server's workers), and they keep running after you close the terminal. Starting the same folder and mode twice points you at the running one instead; add `--dup` (`-d`) to start another copy on its own port.

## Writing your own

Any script works, with or without a `#!` line. Without one, alm runs it with bash (or sh). alm passes these variables to the script:

| Variable | Value |
| --- | --- |
| `ALM_SCRIPT_HOME` | the script's own folder, created on first run: `~/.config/alm/<id>/` |
| `ALM_SCRIPT_ID` | the script's stable id (its first name) |
| `ALM_ALIAS` | the name it was invoked as |
| `ALM_CALLER_PWD` | where you ran it from (only with `# alm:cwd: home`) |
| `ALM_CD_FILE` | a file to write a directory into: your shell `cd`s there when the script exits. Set when the script runs through alm's shell integration (zsh, bash, fish, PowerShell); empty otherwise |

Scripts normally run in your current directory, so relative paths you pass, like `deploy ./build`, mean what you expect. To have a script start inside its own folder, so it can read `./config` directly, add this line:

```sh
# alm:cwd: home
```

### Completions

Declare completions with `# alm:complete` comments anywhere in the script:

```sh
# alm:complete: start[Start the server] stop logs --verbose   # first argument
# alm:complete start: --port= --detach                        # after `start`
# alm:complete --port: 3000 8080                              # values for --port / --port=
# alm:complete logs: @cmd docker ps --format '{{.Names}}'     # generated live
# alm:complete deploy *: @files                               # any argument after `deploy`
```

- Before the colon is the context. Leave it empty for the first argument, use a subcommand path (`*` matches any word), or a flag to complete that flag's values.
- After the colon come the candidates. Each is a word with an optional `[description]`, or one of:
  - `@files`: complete file names
  - `@dirs`: complete directories
  - `@cmd <command>`: run the command and use each output line as a candidate (`word<TAB>description` adds a description)
- A flag ending in `=` (like `-m=`) completes without a trailing space, so its value can follow straight away.

With no `# alm:complete` lines, alm reads the script itself:
- `case "$1" in` blocks become subcommands, and a trailing `# comment` becomes the description.
- A `case` nested inside one of those blocks becomes that subcommand's own subcommands.
- Option loops and `getopts` become flags.
- Anything else completes file names.

`alm script` prints what it found when you save.

Edit a saved script with `alm edit <name>`. To keep a script in a repo and have edits apply immediately, save it with `--link` instead of copying it.
