package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
)

// serveOpt is one way to run a folder.
type serveOpt struct {
	Mode, Cmd, What string
}

// detectCtx changes what detection writes: inside a sandbox container the
// server has to listen on 0.0.0.0 and use the container's own tools.
type detectCtx struct {
	sandbox bool
}

func exists(dir, name string) bool {
	_, err := os.Stat(filepath.Join(dir, name))
	return err == nil
}

func readText(dir, name string) string {
	b, _ := os.ReadFile(filepath.Join(dir, name))
	return string(b)
}

func have(tool string) bool {
	_, err := exec.LookPath(tool)
	return err == nil
}

// serveOptions lists the ways to run dir, best first.
func serveOptions(dir string, c detectCtx) []serveOpt {
	opts := codeOptions(dir, c)
	opts = append(opts, dockerOptions(dir, c)...)
	return append(opts, siteOptions(dir, len(opts) > 0)...)
}

// ---------------------------------------------------------------- node --

type pkgJSON struct {
	Scripts        map[string]string `json:"scripts"`
	PackageManager string            `json:"packageManager"`
}

func readPkg(dir string) (pkgJSON, bool) {
	var p pkgJSON
	b, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return p, false
	}
	json.Unmarshal(b, &p)
	return p, true
}

func pkgManager(dir string, p pkgJSON) string {
	switch {
	case exists(dir, "bun.lock") || exists(dir, "bun.lockb"):
		return "bun"
	case exists(dir, "pnpm-lock.yaml"):
		return "pnpm"
	case exists(dir, "yarn.lock"):
		return "yarn"
	case exists(dir, "package-lock.json"):
		return "npm"
	case strings.HasPrefix(p.PackageManager, "pnpm"):
		return "pnpm"
	case strings.HasPrefix(p.PackageManager, "yarn"):
		return "yarn"
	case strings.HasPrefix(p.PackageManager, "bun"):
		return "bun"
	case have("bun"):
		return "bun"
	}
	return "npm"
}

var (
	envPrefix   = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*=\S* +)*`)
	crossEnv    = regexp.MustCompile(`^cross-env( +[A-Za-z_][A-Za-z0-9_]*=\S*)* +`)
	runnerShell = regexp.MustCompile(`^(bunx|npx|pnpm exec|pnpm dlx|yarn dlx) +`)
)

// portArgs is the flag that sets the port, for tools that ignore $PORT; in a
// sandbox also the flag that makes them listen beyond the container.
func portArgs(script string, c detectCtx) string {
	s := envPrefix.ReplaceAllString(script, "")
	s = crossEnv.ReplaceAllString(s, "")
	s = runnerShell.ReplaceAllString(s, "")
	if strings.Contains(s, "&&") || strings.Contains(s, "||") || strings.Contains(s, ";") || strings.Contains(s, "|") {
		return ""
	}
	for _, p := range []string{"concurrently", "turbo", "nx", "run-p", "npm-run-all"} {
		if strings.HasPrefix(s, p) {
			return ""
		}
	}
	host := func(flag string) string {
		if c.sandbox {
			return " " + flag
		}
		return ""
	}
	switch {
	case s == "vite" || strings.HasPrefix(s, "vite ") || strings.HasPrefix(s, "remix vite:") || strings.HasPrefix(s, "react-router dev"):
		return "--port $PORT --strictPort" + host("--host 0.0.0.0")
	case strings.HasPrefix(s, "astro ") || strings.HasPrefix(s, "nuxt ") || strings.HasPrefix(s, "nuxi ") || strings.HasPrefix(s, "svelte-kit "):
		return "--port $PORT" + host("--host 0.0.0.0")
	case strings.HasPrefix(s, "ng serve") || strings.HasPrefix(s, "wrangler "):
		return "--port $PORT" + host("--host 0.0.0.0")
	case strings.HasPrefix(s, "next "):
		return "-p $PORT" + host("-H 0.0.0.0")
	case s == "serve" || strings.HasPrefix(s, "serve "):
		return "-l $PORT"
	}
	return ""
}

func pkgRun(pm string, p pkgJSON, name string, c detectCtx) string {
	extra := portArgs(p.Scripts[name], c)
	switch pm {
	case "npm":
		if extra != "" {
			return "npm run " + name + " -- " + extra
		}
		return "npm run " + name
	case "yarn":
		return strings.TrimSpace("yarn " + name + " " + extra)
	}
	return strings.TrimSpace(pm + " run " + name + " " + extra)
}

// ------------------------------------------------------------- python --

func pyRunner(dir string, c detectCtx) string {
	if c.sandbox {
		// Packages go into the mounted folder, so they outlive the container.
		if exists(dir, "uv.lock") {
			return "uv run"
		}
		if exists(dir, "requirements.txt") {
			return ".venv-sandbox/bin/python -m"
		}
		return "python3 -m"
	}
	switch {
	case have("uv") && (exists(dir, "uv.lock") || exists(dir, "pyproject.toml")):
		return "uv run"
	case exists(dir, ".venv/bin/python"):
		return ".venv/bin/python -m"
	}
	return "python3 -m"
}

// pyExe is the runner for a script rather than a module.
func pyExe(runner string) string {
	if runner == "uv run" {
		return "uv run python"
	}
	return strings.TrimSuffix(runner, " -m")
}

func codeOptions(dir string, c detectCtx) []serveOpt {
	var o []serveOpt
	add := func(mode, cmd, what string) { o = append(o, serveOpt{mode, cmd, what}) }
	bind := "127.0.0.1"
	if c.sandbox {
		bind = "0.0.0.0"
	}

	if p, ok := readPkg(dir); ok {
		pm := pkgManager(dir, p)
		has := func(k string) bool { _, ok := p.Scripts[k]; return ok }
		switch {
		case has("dev"):
			add("dev", pkgRun(pm, p, "dev", c), pm+" dev server")
		case has("serve"):
			add("dev", pkgRun(pm, p, "serve", c), pm+" serve script")
		case has("develop"):
			add("dev", pkgRun(pm, p, "develop", c), pm+" develop script")
		}
		if has("start") {
			add("start", pkgRun(pm, p, "start", c), "start script")
		}
		if has("build") && has("start") {
			add("build", pm+" run build && "+pkgRun(pm, p, "start", c), "build, then start")
		}
		if has("preview") {
			if has("build") {
				add("preview", pm+" run build && "+pkgRun(pm, p, "preview", c), "build, then preview")
			} else {
				add("preview", pkgRun(pm, p, "preview", c), "preview")
			}
		}
	}
	if exists(dir, "deno.json") || exists(dir, "deno.jsonc") {
		t := readText(dir, "deno.json") + readText(dir, "deno.jsonc")
		if strings.Contains(t, `"dev"`) {
			add("dev", "deno task dev", "deno task")
		}
		if strings.Contains(t, `"start"`) {
			add("start", "deno task start", "deno task")
		}
	}
	if exists(dir, "go.mod") {
		if exists(dir, ".air.toml") && have("air") && !c.sandbox {
			add("dev", "air", "go, live reload (air)")
		} else {
			add("dev", "go run .", "go run")
		}
		add("build", `go build -o "$SERVE_BIN" . && exec "$SERVE_BIN"`, "go build, then run the binary")
	}
	if exists(dir, "manage.py") {
		add("dev", pyExe(pyRunner(dir, c))+" manage.py runserver "+bind+":$PORT", "django")
	} else if exists(dir, "pyproject.toml") || exists(dir, "requirements.txt") || globAny(dir, "*.py") {
		py := pyRunner(dir, c)
		deps := strings.ToLower(readText(dir, "pyproject.toml") + readText(dir, "requirements.txt"))
		app := ""
		for _, f := range []string{"main.py", "app.py", "server.py", "app/main.py", "src/main.py"} {
			if exists(dir, f) {
				app = f
				break
			}
		}
		src := strings.ToLower(readText(dir, app))
		switch {
		case app != "" && (strings.Contains(deps, "fastapi") || strings.Contains(deps, "uvicorn") || strings.Contains(src, "fastapi(")):
			mod := strings.ReplaceAll(strings.TrimSuffix(app, ".py"), "/", ".")
			mod = strings.TrimPrefix(mod, "src.")
			h := ""
			if c.sandbox {
				h = " --host 0.0.0.0"
			}
			add("dev", py+" uvicorn "+mod+":app --reload --port $PORT"+h, "fastapi (uvicorn --reload)")
			add("start", py+" uvicorn "+mod+":app --host 0.0.0.0 --port $PORT", "fastapi (uvicorn)")
		case app != "" && (strings.Contains(deps, "flask") || strings.Contains(src, "flask(")):
			h := ""
			if c.sandbox {
				h = " --host 0.0.0.0"
			}
			add("dev", py+" flask --app "+strings.TrimSuffix(app, ".py")+" run --debug --port $PORT"+h, "flask")
		case app != "" && (strings.Contains(deps, "streamlit") || strings.Contains(src, "import streamlit")):
			add("dev", py+" streamlit run "+app+" --server.port $PORT", "streamlit")
		case app != "":
			add("dev", pyExe(py)+" "+app, "python "+app+" ($PORT is set)")
		}
	}
	if exists(dir, "Cargo.toml") {
		add("dev", "cargo run", "cargo run")
		add("build", "cargo run --release", "cargo, release build")
	}
	if exists(dir, "Gemfile") {
		switch {
		case exists(dir, "bin/rails") || exists(dir, "config/application.rb"):
			add("dev", "bundle exec rails server -p $PORT -b "+bind, "rails")
		case exists(dir, "config.ru"):
			add("dev", "bundle exec rackup -p $PORT -o "+bind, "rack")
		}
	}
	if exists(dir, "artisan") {
		add("dev", "php artisan serve --host="+bind+" --port=$PORT", "laravel")
	} else if exists(dir, "composer.json") || exists(dir, "index.php") || exists(dir, "public/index.php") {
		root := ""
		if exists(dir, "public/index.php") {
			root = " -t public"
		}
		add("dev", "php -S "+bind+":$PORT"+root, "php built-in server")
	}
	if exists(dir, "Makefile") {
		mk := readText(dir, "Makefile")
		for _, t := range []string{"dev", "serve", "run", "start"} {
			if regexp.MustCompile(`(?m)^` + t + `:`).MatchString(mk) {
				add("dev", "make "+t, "Makefile target")
				break
			}
		}
	}
	if web := procfileWeb(dir); web != "" {
		add("start", web, "Procfile web")
	}
	return o
}

func procfileWeb(dir string) string {
	f, err := os.Open(filepath.Join(dir, "Procfile"))
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(strings.TrimSpace(sc.Text()), "web:"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func globAny(dir, pat string) bool {
	m, _ := filepath.Glob(filepath.Join(dir, pat))
	return len(m) > 0
}

// --------------------------------------------------------------- docker --

func composeFile(dir string) string {
	for _, f := range []string{"compose.yaml", "compose.yml", "docker-compose.yml", "docker-compose.yaml"} {
		if exists(dir, f) {
			return f
		}
	}
	return ""
}

var exposeRe = regexp.MustCompile(`(?mi)^\s*EXPOSE\s+(\d+)`)

func dockerfilePort(dir string) string {
	if m := exposeRe.FindStringSubmatch(readText(dir, "Dockerfile")); m != nil {
		return m[1]
	}
	return ""
}

func dockerOptions(dir string, c detectCtx) []serveOpt {
	if c.sandbox {
		return nil // already a container
	}
	var o []serveOpt
	if composeFile(dir) != "" {
		o = append(o, serveOpt{"compose", `docker compose -p "$SERVE_DOCKER" -f "$SERVE_COMPOSE" up --build`, "docker compose (" + composeFile(dir) + ")"})
	}
	if exists(dir, "Dockerfile") {
		in := dockerfilePort(dir)
		what := "Dockerfile"
		if in == "" {
			in = "$PORT"
			what += " ($PORT is set)"
		} else {
			what += ", port " + in
		}
		o = append(o, serveOpt{"docker",
			`docker rm -f "$SERVE_DOCKER" >/dev/null 2>&1; docker build -t "$SERVE_DOCKER" . && exec docker run --rm --name "$SERVE_DOCKER" --env-file "$SERVE_ENV_FILE" -e PORT=` + in + ` -p 127.0.0.1:$PORT:` + in + ` "$SERVE_DOCKER"`,
			what})
	}
	return o
}

// ---------------------------------------------------------------- sites --

func staticCmd(d string) string {
	q := shellQuote(d)
	switch {
	case have("bunx"):
		return "bunx serve " + q + " -l $PORT"
	case have("npx"):
		return "npx --yes serve " + q + " -l $PORT"
	}
	return "python3 -m http.server $PORT -d " + q
}

func siteOptions(dir string, found bool) []serveOpt {
	for _, s := range []string{"dist", "build", "out", "public", "_site"} {
		if exists(dir, s+"/index.html") {
			return []serveOpt{{"static", staticCmd(s), "files in " + s + "/"}}
		}
	}
	if exists(dir, "index.html") || !found {
		return []serveOpt{{"static", staticCmd("."), "files in this folder"}}
	}
	return nil
}

// ------------------------------------------------------------- install --

// installCmd is how to fetch dir's packages, and the files whose change means
// installing again.
func installCmd(dir string, c detectCtx) (cmd string, watch []string) {
	var cmds []string
	if p, ok := readPkg(dir); ok {
		pm := pkgManager(dir, p)
		switch pm {
		case "bun":
			cmds = append(cmds, "bun install")
		case "pnpm":
			if exists(dir, "pnpm-lock.yaml") {
				cmds = append(cmds, "pnpm install --frozen-lockfile")
			} else {
				cmds = append(cmds, "pnpm install")
			}
			if c.sandbox {
				cmds[len(cmds)-1] = "corepack enable && " + cmds[len(cmds)-1]
			}
		case "yarn":
			cmds = append(cmds, "yarn install")
			if c.sandbox {
				cmds[len(cmds)-1] = "corepack enable && " + cmds[len(cmds)-1]
			}
		default:
			if exists(dir, "package-lock.json") {
				cmds = append(cmds, "npm ci")
			} else {
				cmds = append(cmds, "npm install")
			}
		}
		watch = append(watch, "package.json", "bun.lock", "bun.lockb", "pnpm-lock.yaml", "yarn.lock", "package-lock.json")
	}
	switch {
	case exists(dir, "uv.lock") && (have("uv") || c.sandbox):
		cmds = append(cmds, "uv sync")
		watch = append(watch, "pyproject.toml", "uv.lock")
	case exists(dir, "pyproject.toml") && have("uv") && !c.sandbox:
		cmds = append(cmds, "uv sync")
		watch = append(watch, "pyproject.toml")
	case exists(dir, "requirements.txt"):
		if c.sandbox {
			cmds = append(cmds, "python3 -m venv .venv-sandbox && .venv-sandbox/bin/pip install -q -r requirements.txt")
		} else {
			cmds = append(cmds, "python3 -m venv .venv && .venv/bin/pip install -r requirements.txt")
		}
		watch = append(watch, "requirements.txt")
	}
	if exists(dir, "Gemfile") {
		cmds = append(cmds, "bundle install")
		watch = append(watch, "Gemfile", "Gemfile.lock")
	}
	if exists(dir, "composer.json") {
		cmds = append(cmds, "composer install")
		watch = append(watch, "composer.json", "composer.lock")
	}
	return strings.Join(cmds, " && "), watch
}

// installHash fingerprints the files installCmd watches.
func installHash(dir string, watch []string) string {
	h := sha256.New()
	sort.Strings(watch)
	for _, f := range watch {
		h.Write([]byte(f + "\x00" + readText(dir, f) + "\x00"))
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// --------------------------------------------------------------- runtime --

// runtimeOf is the program a command needs first.
func runtimeOf(cmd string) string {
	s := envPrefix.ReplaceAllString(strings.TrimSpace(cmd), "")
	s = strings.TrimPrefix(s, "exec ")
	f := strings.Fields(s)
	if len(f) == 0 {
		return ""
	}
	w := f[0]
	if strings.HasPrefix(w, ".venv/") || strings.HasPrefix(w, "./") || strings.ContainsAny(w[:1], `"'$`) || w == "bin/rails" {
		return ""
	}
	return w
}

// missingRuntime says what isn't installed, with how to get it.
func missingRuntime(cmds ...string) (tool, hint string) {
	for _, c := range cmds {
		for _, part := range regexp.MustCompile(`&&|;`).Split(c, -1) {
			t := runtimeOf(part)
			if t == "" || t == "cd" || have(t) {
				continue
			}
			return t, installHint(t)
		}
	}
	return "", ""
}

func installHint(tool string) string {
	brew := runtime.GOOS == "darwin"
	switch tool {
	case "bun", "bunx":
		if brew {
			return "brew install oven-sh/bun/bun"
		}
		return "curl -fsSL https://bun.sh/install | bash"
	case "pnpm", "yarn":
		return "corepack enable " + tool
	case "npm", "npx", "node":
		if brew {
			return "brew install node"
		}
		return "install Node.js"
	case "deno", "go", "uv", "php", "composer", "ruby":
		if brew {
			return "brew install " + tool
		}
	case "cargo":
		return "curl https://sh.rustup.rs -sSf | sh"
	case "python3":
		if brew {
			return "brew install python"
		}
	case "bundle":
		return "gem install bundler"
	case "docker":
		return "install Docker Desktop, or: brew install colima docker"
	}
	return "install " + tool
}

// sandboxImage is the container image that has the tools cmd needs.
func sandboxImage(cmd string) string {
	if strings.HasPrefix(strings.TrimSpace(cmd), ".venv-sandbox/") {
		return "python:3.12-slim"
	}
	switch runtimeOf(cmd) {
	case "bun", "bunx":
		return "oven/bun:1"
	case "npm", "npx", "pnpm", "yarn", "node", "corepack":
		return "node:22"
	case "deno":
		return "denoland/deno:latest"
	case "uv":
		return "ghcr.io/astral-sh/uv:python3.12-bookworm"
	case "python3", "python", "pip":
		return "python:3.12-slim"
	case "go", "air":
		return "golang:1"
	case "cargo":
		return "rust:1"
	case "bundle", "ruby", "rails":
		return "ruby:3"
	case "php", "composer":
		return "composer:2"
	}
	return ""
}
