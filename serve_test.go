package main

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestParseRepoSpec(t *testing.T) {
	cases := []struct {
		in, source, url, ref, tree string
	}{
		{"github.com/Org/repo", "github.com/Org/repo", "https://github.com/Org/repo.git", "", ""},
		{"GitHub.com/Org/repo.git", "github.com/Org/repo", "https://github.com/Org/repo.git", "", ""},
		{"github.com/o/r@feat/login", "github.com/o/r", "https://github.com/o/r.git", "feat/login", ""},
		{"github.com/o/r@v1.4.0", "github.com/o/r", "https://github.com/o/r.git", "v1.4.0", ""},
		{"github.com/o/r@release:latest", "github.com/o/r", "https://github.com/o/r.git", "release:latest", ""},
		{"github.com/o/r#3f2a9c1", "github.com/o/r", "https://github.com/o/r.git", "3f2a9c1", ""},
		{"https://github.com/o/r/pull/123", "github.com/o/r", "https://github.com/o/r.git", "pr:123", ""},
		{"https://github.com/o/r/commit/abc1234", "github.com/o/r", "https://github.com/o/r.git", "abc1234", ""},
		{"https://github.com/o/r/releases/tag/v2", "github.com/o/r", "https://github.com/o/r.git", "release:v2", ""},
		{"https://github.com/o/r/releases/latest", "github.com/o/r", "https://github.com/o/r.git", "release:latest", ""},
		{"https://github.com/o/r/tree/main/apps/web", "github.com/o/r", "https://github.com/o/r.git", "", "main/apps/web"},
		{"https://gitlab.com/o/r/-/merge_requests/7", "gitlab.com/o/r", "https://gitlab.com/o/r.git", "pr:7", ""},
		{"https://gitlab.com/o/r/-/tree/dev", "gitlab.com/o/r", "https://gitlab.com/o/r.git", "", "dev"},
		{"git@github.com:o/r.git", "github.com/o/r", "git@github.com:o/r.git", "", ""},
		{"git@github.com:o/r.git@dev", "github.com/o/r", "git@github.com:o/r.git", "dev", ""},
		{"codeberg.org/o/r", "codeberg.org/o/r", "https://codeberg.org/o/r.git", "", ""},
	}
	for _, c := range cases {
		r, err := parseRepoSpec(c.in)
		if err != nil {
			t.Errorf("%s: %v", c.in, err)
			continue
		}
		if r.Source != c.source || r.URL != c.url || r.Ref != c.ref || r.tree != c.tree {
			t.Errorf("%s: got source=%s url=%s ref=%s tree=%s", c.in, r.Source, r.URL, r.Ref, r.tree)
		}
	}
	for _, bad := range []string{"github.com/o", "github.com/o/r/wiki/x"} {
		if _, err := parseRepoSpec(bad); err == nil {
			t.Errorf("%s: want an error", bad)
		}
	}
	for s, want := range map[string]bool{
		"github.com/o/r": true, "https://x.org/a/b": true, "git@h.com:a/b": true, "file:///tmp/x": true,
		"./web": false, "web": false, "apps/web": false, "o/r": false,
	} {
		if got := looksLikeRepo(s); got != want {
			t.Errorf("looksLikeRepo(%q) = %v", s, got)
		}
	}
}

func TestShellQuoteRoundTrip(t *testing.T) {
	for _, v := range []string{"", "plain", "bun run dev --port $PORT", "it's", "a\nb\tc", `back\slash`, "~/code/web app"} {
		if got := shellUnquote(shellQuote(v)); got != v {
			t.Errorf("%q → %q → %q", v, shellQuote(v), got)
		}
	}
	// What bash's printf %q wrote, as the old serve.sh saved it.
	for in, want := range map[string]string{
		`bun\ run\ dev\ --port\ \$PORT`: "bun run dev --port $PORT",
		`$'a\nb'`:                       "a\nb",
		`''`:                            "",
		`/Users/me/code/web`:            "/Users/me/code/web",
	} {
		if got := shellUnquote(in); got != want {
			t.Errorf("%s → %q, want %q", in, got, want)
		}
	}
}

func serveTestEnv(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	t.Setenv("ALM_SERVE_DIR", filepath.Join(d, "state"))
	t.Setenv("ALM_SERVE_DATA", filepath.Join(d, "data"))
	t.Setenv("ALM_PROXY_DIR", filepath.Join(d, "proxy"))
	t.Setenv("ALM_PROXY_SERVE_DIR", "")
	t.Setenv("ALM_PROXY_NO_SYSTEM", "1")
	t.Setenv("ALM_SERVE_NO_MIGRATE", "1")
	t.Setenv("NO_COLOR", "1")
	return d
}

func TestServeInstFileCompat(t *testing.T) {
	serveTestEnv(t)
	os.MkdirAll(serveInstDir(), 0o755)
	// Written by the old script with printf %q.
	old := "NAME=web\nDIR=/Users/me/my\\ app\nCMD=bun\\ run\\ dev\\ --port\\ \\$PORT\nPORT=42000\nPID=123\nMODE=dev\nSTARTED=1700000000\nPROXY=''\n"
	os.WriteFile(serveInstFile("web"), []byte(old), 0o644)
	s, err := loadInst("web")
	if err != nil {
		t.Fatal(err)
	}
	if s.Dir != "/Users/me/my app" || s.Cmd != "bun run dev --port $PORT" || s.port() != 42000 || s.Mode != "dev" {
		t.Fatalf("read %+v", s)
	}
	s.Source, s.Ref = "github.com/o/r", "feat/x"
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(serveInstFile("web"))
	if !strings.Contains(string(b), "PORT=42000\n") {
		t.Errorf("proxy reads PORT=…; got:\n%s", b)
	}
	if p, err := servePort("web"); err != nil || p != "42000" {
		t.Errorf("servePort = %q, %v", p, err)
	}
	s2, _ := loadInst("web")
	if s2.Dir != s.Dir || s2.Cmd != s.Cmd || s2.Ref != "feat/x" {
		t.Errorf("round trip: %+v", s2)
	}
	if runtime.GOOS != "windows" && have("bash") {
		out, err := exec.Command("bash", "-c", ". "+serveInstFile("web")+"; printf '%s|%s' \"$DIR\" \"$CMD\"").Output()
		if err != nil || string(out) != "/Users/me/my app|bun run dev --port $PORT" {
			t.Errorf("bash reads %q, %v", out, err)
		}
	}
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestServeDetect(t *testing.T) {
	cmdOf := func(files map[string]string, mode string, c detectCtx) string {
		d := t.TempDir()
		writeFiles(t, d, files)
		for _, o := range serveOptions(d, c) {
			if o.Mode == mode {
				return o.Cmd
			}
		}
		return "(none)"
	}
	host := detectCtx{}
	cases := []struct {
		files map[string]string
		mode  string
		want  string
	}{
		{map[string]string{"package.json": `{"scripts":{"dev":"vite","build":"vite build","preview":"vite preview"}}`, "bun.lock": ""}, "dev", "bun run dev --port $PORT --strictPort"},
		{map[string]string{"package.json": `{"scripts":{"dev":"next dev","start":"next start","build":"next build"}}`, "package-lock.json": "{}"}, "dev", "npm run dev -- -p $PORT"},
		{map[string]string{"package.json": `{"scripts":{"dev":"next dev","start":"next start","build":"next build"}}`, "package-lock.json": "{}"}, "build", "npm run build && npm run start -- -p $PORT"},
		{map[string]string{"package.json": `{"scripts":{"dev":"vite"}}`, "pnpm-lock.yaml": ""}, "dev", "pnpm run dev --port $PORT --strictPort"},
		{map[string]string{"go.mod": "module x"}, "dev", "go run ."},
		{map[string]string{"main.py": "from fastapi import FastAPI\napp = FastAPI()", "requirements.txt": "fastapi"}, "dev", "uvicorn main:app --reload --port $PORT"},
		{map[string]string{"Cargo.toml": ""}, "build", "cargo run --release"},
		{map[string]string{"Gemfile": "", "bin/rails": ""}, "dev", "bundle exec rails server -p $PORT -b 127.0.0.1"},
		{map[string]string{"artisan": ""}, "dev", "php artisan serve --host=127.0.0.1 --port=$PORT"},
		{map[string]string{"Procfile": "web: node server.js --port $PORT\nworker: x"}, "start", "node server.js --port $PORT"},
		{map[string]string{"Makefile": "build:\n\tgo build\nserve:\n\tgo run ."}, "dev", "make serve"},
		{map[string]string{"compose.yaml": "services: {}"}, "compose", `docker compose -p "$SERVE_DOCKER" -f "$SERVE_COMPOSE" up --build`},
		{map[string]string{"Dockerfile": "FROM nginx\nEXPOSE 80"}, "docker", `-e PORT=80 -p 127.0.0.1:$PORT:80`},
		{map[string]string{"dist/index.html": ""}, "static", "serve"},
	}
	for _, c := range cases {
		got := cmdOf(c.files, c.mode, host)
		if !strings.Contains(got, c.want) {
			t.Errorf("%v %s: got %q, want it to contain %q", keys(c.files), c.mode, got, c.want)
		}
	}
	// In a sandbox the server must listen beyond the container.
	if got := cmdOf(map[string]string{"package.json": `{"scripts":{"dev":"vite"}}`, "bun.lock": ""}, "dev", detectCtx{sandbox: true}); !strings.Contains(got, "--host 0.0.0.0") {
		t.Errorf("sandbox vite: %q", got)
	}
	if got := cmdOf(map[string]string{"main.py": "import flask\napp = Flask(__name__)", "requirements.txt": "flask"}, "dev", detectCtx{sandbox: true}); !strings.HasPrefix(got, ".venv-sandbox/bin/python -m flask") || !strings.Contains(got, "--host 0.0.0.0") {
		t.Errorf("sandbox flask: %q", got)
	}
}

func keys(m map[string]string) []string {
	var k []string
	for n := range m {
		k = append(k, n)
	}
	return k
}

func TestInstallCmd(t *testing.T) {
	d := t.TempDir()
	writeFiles(t, d, map[string]string{"package.json": `{}`, "package-lock.json": "{}", "requirements.txt": "x", "Gemfile": ""})
	cmd, watch := installCmd(d, detectCtx{})
	if !strings.HasPrefix(cmd, "npm ci && ") || !strings.Contains(cmd, ".venv/bin/pip install -r requirements.txt") || !strings.HasSuffix(cmd, "bundle install") {
		t.Errorf("install: %q", cmd)
	}
	h1 := installHash(d, watch)
	writeFiles(t, d, map[string]string{"package-lock.json": `{"changed":1}`})
	if installHash(d, watch) == h1 {
		t.Error("hash should change with the lockfile")
	}
}

func TestMissingRuntime(t *testing.T) {
	if tool, _ := missingRuntime("surely-not-installed-tool run dev"); tool != "surely-not-installed-tool" {
		t.Errorf("got %q", tool)
	}
	if tool, _ := missingRuntime(`go build -o "$SERVE_BIN" . && exec "$SERVE_BIN"`); tool != "" && tool != "go" {
		t.Errorf("$SERVE_BIN isn't a tool: %q", tool)
	}
	if tool, _ := missingRuntime("FOO=1 sh -c true"); tool != "" {
		t.Errorf("env prefix: %q", tool)
	}
}

func TestShellJoin(t *testing.T) {
	if got := shellJoin([]string{"python3", "-m", "http.server", "$PORT"}); got != "python3 -m http.server $PORT" {
		t.Errorf("got %q", got)
	}
	if got := shellJoin([]string{"echo", "it's"}); got != `echo 'it'\''s'` {
		t.Errorf("got %q", got)
	}
}

// gitRepo makes a repo with main (two commits), tag v1 and branch feat/x,
// each serving its VERSION file.
func gitRepo(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	run := func(args ...string) {
		c := exec.Command("git", args...)
		c.Dir = d
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	run("init", "-q", "-b", "main")
	writeFiles(t, d, map[string]string{
		"VERSION": "one",
		"app.py": `import os, http.server, socketserver
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200); self.end_headers(); self.wfile.write(open("VERSION").read().encode())
    def log_message(self, *a): pass
# TCPServer, not HTTPServer: HTTPServer looks up the host name first, which
# takes seconds on some CI machines while the port already listens.
socketserver.TCPServer.allow_reuse_address = True
socketserver.TCPServer(("127.0.0.1", int(os.environ["PORT"])), H).serve_forever()
`,
	})
	run("add", "-A")
	run("commit", "-qm", "one")
	run("tag", "v1")
	writeFiles(t, d, map[string]string{"VERSION": "two"})
	run("commit", "-qam", "two")
	run("checkout", "-qb", "feat/x")
	writeFiles(t, d, map[string]string{"VERSION": "feat", "web/index.html": "web"})
	run("add", "-A")
	run("commit", "-qm", "feat")
	run("checkout", "-q", "main")
	return d
}

func get(t *testing.T, port string) string {
	t.Helper()
	c := &http.Client{Timeout: 5 * time.Second}
	r, err := c.Get("http://127.0.0.1:" + port)
	if err != nil {
		return "error: " + err.Error()
	}
	defer r.Body.Close()
	b := make([]byte, 64)
	n, _ := r.Body.Read(b)
	return strings.TrimSpace(string(b[:n]))
}

func TestServeRepoEndToEnd(t *testing.T) {
	if !serveSupported || !have("git") || !have("python3") {
		t.Skip("needs process groups, git and python3")
	}
	serveTestEnv(t)
	t.Setenv("SERVE_PORT_BASE", "47310")
	repo := "file://" + gitRepo(t)
	t.Cleanup(func() {
		for _, s := range serveAll() {
			stopInst(s, true)
		}
	})

	if err := cmdServe([]string{repo, "-y", "-w", "15"}); err != nil {
		t.Fatal(err)
	}
	names := serveNames()
	if len(names) != 1 {
		t.Fatalf("instances: %v", names)
	}
	m, _ := loadInst(names[0])
	if m.Ref != "main" || m.RefKind != "branch" || get(t, m.Port) != "two" {
		t.Fatalf("main: %+v → %s", m, get(t, m.Port))
	}

	// Another ref of the same repo: its own name, checkout and port.
	if err := cmdServe([]string{repo + "@v1", "-y", "-w", "15"}); err != nil {
		t.Fatal(err)
	}
	if err := cmdServe([]string{"--branch", "feat/x", repo, "-y", "-w", "15"}); err != nil {
		t.Fatal(err)
	}
	tag, err := loadInst(m.Name + "-v1")
	if err != nil {
		t.Fatalf("tag instance: %v (have %v)", err, serveNames())
	}
	feat, err := loadInst(m.Name + "-feat-x")
	if err != nil {
		t.Fatalf("branch instance: %v (have %v)", err, serveNames())
	}
	if get(t, tag.Port) != "one" || get(t, feat.Port) != "feat" {
		t.Errorf("tag → %s, feat → %s", get(t, tag.Port), get(t, feat.Port))
	}
	if tag.Port == m.Port || feat.Port == m.Port || tag.Port == feat.Port || tag.Checkout == m.Checkout {
		t.Errorf("ports %s %s %s, checkouts %s %s", m.Port, tag.Port, feat.Port, m.Checkout, tag.Checkout)
	}

	// Asking again finds the running one instead of starting a twin.
	if err := cmdServe([]string{repo, "-y"}); err != nil {
		t.Fatal(err)
	}
	if n := len(serveNames()); n != 3 {
		t.Errorf("a twin was started: %v", serveNames())
	}

	// A new commit upstream: pull moves the checkout and restarts.
	src := strings.TrimPrefix(repo, "file://")
	writeFiles(t, src, map[string]string{"VERSION": "three"})
	c := exec.Command("git", "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qam", "three")
	c.Dir = src
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	if err := cmdServe([]string{"pull", m.Name, "-w", "15"}); err != nil {
		t.Fatal(err)
	}
	m, _ = loadInst(m.Name)
	if got := get(t, m.Port); got != "three" {
		t.Errorf("after pull: %s", got)
	}
	// A pinned tag has nothing to pull.
	if err := cmdServe([]string{"pull", tag.Name}); err != nil {
		t.Error(err)
	}

	// A folder inside the repo.
	if err := cmdServe([]string{"static", repo + "@feat/x", "--subdir", "web", "-y", "-w", "15"}); err != nil {
		t.Fatal(err)
	}
	if w, err := loadInst("web"); err != nil || w.Subdir != "web" || !strings.HasSuffix(w.Dir, string(os.PathSeparator)+"web") {
		t.Errorf("subdir instance: %+v %v", w, err)
	}

	// Stop, forget and purge.
	if err := cmdServe([]string{"rm", feat.Name, "--purge"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(feat.Checkout); !os.IsNotExist(err) {
		t.Errorf("checkout still there: %v", err)
	}
	if err := cmdServe([]string{"stop", "--all"}); err != nil {
		t.Fatal(err)
	}
	for _, s := range serveAll() {
		if groupAlive(s.pid()) {
			t.Errorf("%s still running", s.Name)
		}
	}
}

func TestServeFolderAndProxyLink(t *testing.T) {
	if !serveSupported || !have("python3") {
		t.Skip("needs process groups and python3")
	}
	serveTestEnv(t)
	t.Setenv("SERVE_PORT_BASE", "47330")
	d := t.TempDir()
	writeFiles(t, d, map[string]string{"index.html": "hello"})
	t.Cleanup(func() {
		for _, s := range serveAll() {
			stopInst(s, true)
		}
	})
	if err := cmdServe([]string{"run", d, "-n", "site", "--proxy", "site.localhost", "--", "python3", "-m", "http.server", "$PORT", "--bind", "127.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	s, _ := loadInst("site")
	if get(t, s.Port) == "" || !strings.HasPrefix(serveURL(s), "https://site.localhost") {
		t.Fatalf("url %s, body %q", serveURL(s), get(t, s.Port))
	}
	r, err := proxyLookup("site", "serve")
	if err != nil || r.Target != "site" {
		t.Fatalf("proxy link: %+v %v", r, err)
	}
	// The port is taken now: -p on it names the holder.
	err = cmdServe([]string{"run", d, "-n", "other", "-p", s.Port, "--", "true"})
	if err == nil || !strings.Contains(err.Error(), "by site") {
		t.Errorf("want 'in use (by site)', got %v", err)
	}
	// Several at once, by name; one that isn't there doesn't stop the rest.
	if err := cmdServe([]string{"run", d, "--dup", "-n", "two", "--", "python3", "-m", "http.server", "$PORT", "--bind", "127.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	running := func() string {
		return strings.Join(strings.Fields(stdout(t, func() error { return cmdServe([]string{"ls", "-q"}) })), " ")
	}
	if got := running(); got != "site two" {
		t.Errorf("running: %q", got)
	}
	if err := cmdServe([]string{"restart", "-q", "site", "two"}); err != nil || running() != "site two" {
		t.Errorf("restart of two: %v, running %q", err, running())
	}
	if err := cmdServe([]string{"stop", "nope", "two"}); err == nil || !strings.Contains(err.Error(), "nope") || running() != "site" {
		t.Errorf("stop of two: %v, running %q", err, running())
	}
	if out := stdout(t, func() error {
		return cmdServe([]string{"ls", "-f", "status=stopped", "--format", "{{.Name}} {{.Status}}"})
	}); out != "two stopped\n" {
		t.Errorf("stopped ones: %q", out)
	}
	if err := cmdServe([]string{"rm", "site", "two"}); err != nil {
		t.Fatal(err)
	}
	if _, err := proxyLookup("site", "serve"); err == nil {
		t.Error("rm should unlink the proxy name")
	}
}

func TestCompleteServe(t *testing.T) {
	serveTestEnv(t)
	(&serveInst{Name: "web", Port: "1", Source: "github.com/o/r", Ref: "main"}).save()
	var got []string
	completeServe(nil, func(n, d string) { got = append(got, n) })
	for _, w := range []string{"dev", "pull", "ls", "github.com/o/r"} {
		if !slicesContains(got, w) {
			t.Errorf("missing %s in %v", w, got)
		}
	}
	got = nil
	completeServe([]string{"stop"}, func(n, d string) { got = append(got, n) })
	if len(got) != 1 || got[0] != "web" {
		t.Errorf("stop: %v", got)
	}
}

func TestMigrateServeAlias(t *testing.T) {
	tempStore(t)
	t.Setenv("ALM_SERVE_NO_MIGRATE", "")
	src := filepath.Join(t.TempDir(), "serve.sh")
	os.WriteFile(src, []byte("#!/usr/bin/env bash\n# serve — run any project (or a plain folder) in the background\n"), 0o644)
	if err := cmdScript([]string{src}); err != nil {
		t.Fatal(err)
	}
	st, _ := loadStore()
	if a := st.Get("serve"); a == nil || a.Script == nil {
		t.Fatalf("setup: %+v", a)
	}
	migrateServeAlias()
	st, _ = loadStore()
	a := st.Get("serve")
	if a == nil || a.Script != nil || a.Command != "alm serve" {
		t.Fatalf("after: %+v", a)
	}
	// A different script named serve is left alone.
	other := filepath.Join(t.TempDir(), "serve.sh")
	os.WriteFile(other, []byte("echo mine\n"), 0o644)
	st.Remove("serve")
	st.Save()
	cmdScript([]string{other})
	migrateServeAlias()
	st, _ = loadStore()
	if a := st.Get("serve"); a == nil || a.Script == nil {
		t.Errorf("someone else's serve script was replaced: %+v", a)
	}
}
