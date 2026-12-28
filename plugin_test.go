package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func pluginTestEnv(t *testing.T) {
	t.Helper()
	tempStore(t)
	t.Setenv("ALM_PLUGIN_NO_SERVICES", "1")
	t.Setenv("ALM_PLUGINS_URL", "http://127.0.0.1:1") // never the real GitHub
}

// makePlugin writes a plugin folder; manifest is plugin.json without name,
// version and api.
func makePlugin(t *testing.T, name, version, manifest string) string {
	t.Helper()
	dir := t.TempDir()
	if manifest == "" {
		manifest = `"commands":[{"name":"` + name + `","summary":"The ` + name + ` command","complete":true}]`
	}
	body := fmt.Sprintf(`{"api":1,"name":%q,"version":%q,"summary":"Test plugin",%s}`, name, version, manifest)
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	self, _ := os.Executable()
	exe := pluginExe(dir, name)
	if os.Link(self, exe) != nil {
		b, err := os.ReadFile(self)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(exe, b, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// plugins runs `alm plugins ARGS…` in a process without a terminal.
func plugins(t *testing.T, args ...string) (string, error) {
	t.Helper()
	out, err := almCmd(append([]string{"plugins"}, args...)...).CombinedOutput()
	return string(out), err
}

func mustPlugins(t *testing.T, args ...string) string {
	t.Helper()
	out, err := plugins(t, args...)
	if err != nil {
		t.Fatalf("alm plugins %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func failPlugins(t *testing.T, want string, args ...string) {
	t.Helper()
	out, err := plugins(t, args...)
	if err == nil || !strings.Contains(out, want) {
		t.Errorf("alm plugins %s: want an error with %q, got %v\n%s", strings.Join(args, " "), want, err, out)
	}
}

// pluginStatus is "name version status" for each installed plugin.
func pluginStatus(t *testing.T) string {
	t.Helper()
	var rows []struct{ Name, Version, Status string }
	if err := json.Unmarshal([]byte(mustPlugins(t, "ls", "-a", "--json")), &rows); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range rows {
		out = append(out, r.Name+" "+r.Version+" "+r.Status)
	}
	return strings.Join(out, "; ")
}

func wantStatus(t *testing.T, want string) {
	t.Helper()
	if got := pluginStatus(t); got != want {
		t.Errorf("plugins: %q, want %q", got, want)
	}
	d, _ := pluginsDir()
	if left, _ := filepath.Glob(filepath.Join(d, ".new-*")); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestPluginLifecycle(t *testing.T) {
	pluginTestEnv(t)
	wantStatus(t, "")
	dir := makePlugin(t, "demo", "1.0.0", `"setup":true,"teardown":true,"commands":[{"name":"demo","aliases":["dm"],"summary":"Say it","complete":true}]`)
	mustPlugins(t, "install", dir)
	wantStatus(t, "demo 1.0.0 on")
	if out := mustPlugins(t, "install", dir); !strings.Contains(out, "already installed") {
		t.Errorf("installing it twice: %s", out)
	}

	run := func(args ...string) (string, int) {
		cmd := almCmd(args...)
		out, err := cmd.CombinedOutput()
		var ee *exec.ExitError
		if err != nil && !errors.As(err, &ee) {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out)), cmd.ProcessState.ExitCode()
	}
	// Its short name works, flags reach it untouched, and so does its status.
	if out, code := run("dm", "a b", "--help"); out != "demo|1|data|demo,a b,--help" || code != 0 {
		t.Errorf("run: %q %d", out, code)
	}
	if _, code := run("demo", "fail"); code != 3 {
		t.Errorf("exit code %d, want 3", code)
	}
	if out, _ := run("--help"); !strings.Contains(out, "PLUGINS") || !strings.Contains(out, "Say it") {
		t.Errorf("help doesn't list it:\n%s", out)
	}
	if out, _ := run("__complete", "commands"); !slices.Contains(strings.Fields(out), "demo") {
		t.Errorf("commands: %q", out)
	}
	if out, _ := run("__complete", "plugin", "zsh", "demo", "cur:s", "x", "y"); strings.ReplaceAll(out, "\r", "") != "start:Start it\nafter\\:x,y\n@files" {
		t.Errorf("completion: %q", out)
	}
	if out, _ := run("__complete", "plugin", "plain", "plugins", "", "rm"); out != "demo" {
		t.Errorf("completing plugin names: %q", out)
	}

	mustPlugins(t, "disable", "demo")
	wantStatus(t, "demo 1.0.0 off")
	if out, code := run("demo"); code == 0 || !strings.Contains(out, "alm plugins enable demo") {
		t.Errorf("a disabled plugin ran, or didn't say why: %q", out)
	}
	mustPlugins(t, "enable", "demo")

	// An update from the same folder, then removal; the data stays.
	b, _ := os.ReadFile(filepath.Join(dir, "plugin.json"))
	os.WriteFile(filepath.Join(dir, "plugin.json"), bytes.Replace(b, []byte("1.0.0"), []byte("1.1.0"), 1), 0o644)
	mustPlugins(t, "update")
	wantStatus(t, "demo 1.1.0 on")
	d, _ := pluginsDir()
	if es, _ := os.ReadDir(filepath.Join(d, "demo", "versions")); len(es) != 1 {
		t.Errorf("old versions were kept: %v", es)
	}
	mustPlugins(t, "rm", "demo")
	wantStatus(t, "")
	log, err := os.ReadFile(filepath.Join(d, "demo", "data", "log"))
	if err != nil || strings.Join(strings.Fields(string(log)), " ") != "__setup __setup __teardown" {
		t.Errorf("hooks ran as %q (%v)", log, err)
	}
	if _, code := run("demo"); code == 0 {
		t.Error("a removed plugin still runs")
	}
	mustPlugins(t, "install", dir)
	failPlugins(t, "--yes", "rm", "demo", "--purge")
	wantStatus(t, "demo 1.1.0 on")
	mustPlugins(t, "rm", "demo", "--purge", "-y")
	if _, err := os.Stat(filepath.Join(d, "demo")); err == nil {
		t.Error("--purge left the plugin's folder")
	}
}

func TestPluginFailedHooks(t *testing.T) {
	pluginTestEnv(t)
	dir := makePlugin(t, "demo", "1.0.0", `"setup":true,"teardown":true`)
	t.Setenv("DEMO_FAIL", "__setup")
	failPlugins(t, "wasn't installed", "install", dir)
	wantStatus(t, "")
	t.Setenv("DEMO_FAIL", "__teardown")
	mustPlugins(t, "install", dir)
	failPlugins(t, "still installed", "rm", "demo")
	wantStatus(t, "demo 1.0.0 on")
	t.Setenv("ALM_PLUGIN_HOOK", "1")
	failPlugins(t, "can't change plugins", "disable", "demo")
}

func TestPluginLinked(t *testing.T) {
	pluginTestEnv(t)
	dir := makePlugin(t, "demo", "1.0.0", "")
	mustPlugins(t, "install", "--link", dir)
	b, _ := os.ReadFile(filepath.Join(dir, "plugin.json"))
	os.WriteFile(filepath.Join(dir, "plugin.json"), bytes.Replace(b, []byte("1.0.0"), []byte("2.0.0"), 1), 0o644)
	wantStatus(t, "demo 2.0.0 on")
	mustPlugins(t, "rm", "demo")
	if _, err := os.Stat(filepath.Join(dir, "plugin.json")); err != nil {
		t.Error("removing a linked plugin deleted the author's folder")
	}
}

func TestPluginRefused(t *testing.T) {
	pluginTestEnv(t)
	for want, manifest := range map[string]string{
		"needs a newer alm":        `"api":99`,
		"already has":              `"commands":[{"name":"proxy","summary":""}]`,
		"access is":                `"tools":[{"name":"x","description":"","access":"all"}]`,
		"must be lower-case":       `"commands":[{"name":"../x","summary":""}]`,
		"isn't a plugin name":      `"requires":[{"name":"A B"}]`,
		"service":                  `"services":[{"name":"a/b","args":[]}]`,
		"only":                     `"os":["plan9"]`,
		"isn't like 1.2.3":         `"version":"../../x"`,
		"one of alm's own command": `"name":"serve"`,
	} {
		failPlugins(t, want, "install", makePlugin(t, "demo", "1.0.0", manifest))
	}
	empty := t.TempDir()
	failPlugins(t, "no plugin.json", "install", empty)
	failPlugins(t, "isn't a plugin name", "install", "ftp://x/y")
	failPlugins(t, "no plugin named", "rm", "nope")
	noExe := makePlugin(t, "demo", "1.0.0", "")
	os.Remove(pluginExe(noExe, "demo"))
	failPlugins(t, "has no program", "install", noExe)
	wantStatus(t, "")

	mustPlugins(t, "install", makePlugin(t, "one", "1.0.0", ""))
	failPlugins(t, "both bring", "install", makePlugin(t, "two", "1.0.0", `"commands":[{"name":"two","aliases":["one"],"summary":""}]`))
	wantStatus(t, "one 1.0.0 on")
}

func TestPluginDamaged(t *testing.T) {
	pluginTestEnv(t)
	mustPlugins(t, "install", makePlugin(t, "bad", "1.0.0", ""), makePlugin(t, "good", "1.0.0", ""))
	d, _ := pluginsDir()
	os.WriteFile(filepath.Join(d, "bad", "state.json"), []byte("{"), 0o644)
	if out, err := almCmd("good").CombinedOutput(); err != nil {
		t.Errorf("one damaged plugin broke another: %v\n%s", err, out)
	}
	if out, err := almCmd("ls").CombinedOutput(); err != nil {
		t.Errorf("one damaged plugin broke alm ls: %v\n%s", err, out)
	}
	if got := pluginStatus(t); !strings.Contains(got, "good 1.0.0 on") || strings.Contains(got, "bad  on") {
		t.Errorf("status %q", got)
	}
	mustPlugins(t, "install", makePlugin(t, "bad", "1.0.0", ""))
	wantStatus(t, "bad 1.0.0 on; good 1.0.0 on")
}

// releases serves plugin folders as GitHub releases of ORG/REPO.
type releases struct {
	t      *testing.T
	latest map[string]string // repo → tag
	files  map[string][]byte // path → contents
}

func newReleases(t *testing.T) *releases {
	r := &releases{t: t, latest: map[string]string{}, files: map[string][]byte{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if repo, ok := strings.CutSuffix(q.URL.Path, "/releases/latest"); ok && r.latest[repo[1:]] != "" {
			http.Redirect(w, q, repo+"/releases/tag/"+r.latest[repo[1:]], http.StatusFound)
			return
		}
		b, ok := r.files[q.URL.Path]
		if !ok {
			http.NotFound(w, q)
			return
		}
		w.Write(b)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("ALM_PLUGINS_URL", srv.URL)
	return r
}

func (r *releases) add(repo, tag, dir string) {
	r.t.Helper()
	var buf bytes.Buffer
	gz, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	tw := tar.NewWriter(gz)
	es, _ := os.ReadDir(dir)
	for _, e := range es {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			r.t.Fatal(err)
		}
		tw.WriteHeader(&tar.Header{Name: e.Name(), Mode: 0o755, Size: int64(len(b)), Typeflag: tar.TypeReg})
		tw.Write(b)
	}
	tw.Close()
	gz.Close()
	r.put(repo, tag, buf.Bytes())
}

func (r *releases) put(repo, tag string, archive []byte) {
	asset := repo[strings.Index(repo, "/")+1:] + "_" + runtime.GOOS + "_" + runtime.GOARCH + ".tar.gz"
	base := "/" + repo + "/releases/download/" + tag + "/"
	r.files[base+asset] = archive
	r.files[base+"checksums.txt"] = fmt.Appendf(nil, "%x  %s\n", sha256.Sum256(archive), asset)
	r.latest[repo] = tag
}

func TestPluginDependencies(t *testing.T) {
	pluginTestEnv(t)
	r := newReleases(t)
	r.add("phuzle/alm-base", "v1.0.0", makePlugin(t, "base", "1.0.0", ""))
	r.add("phuzle/alm-top", "v1.0.0", makePlugin(t, "top", "1.0.0",
		`"requires":[{"name":"base","version":"1.0.0"},{"name":"serve"}],"enhances":[{"name":"extra","why":"extra adds more"}]`))

	// Without a terminal it neither installs quietly nor hangs.
	failPlugins(t, "--yes", "install", "top")
	failPlugins(t, "missing: base (needed by top)", "install", "top", "--no-deps", "--yes")
	wantStatus(t, "")
	if out := mustPlugins(t, "install", "top", "--yes"); !strings.Contains(out, "optional: extra adds more (alm plugins install extra)") {
		t.Errorf("no word about the optional plugin:\n%s", out)
	}
	wantStatus(t, "base 1.0.0 on; top 1.0.0 on")

	failPlugins(t, "needed by top", "rm", "base")
	failPlugins(t, "needed by top", "disable", "base")
	mustPlugins(t, "disable", "top", "base")
	failPlugins(t, "needs base, which is off", "enable", "top")
	mustPlugins(t, "enable", "base", "top")

	// A requirement that is there but off is turned on again.
	mustPlugins(t, "rm", "top")
	mustPlugins(t, "disable", "base")
	mustPlugins(t, "install", "top", "--no-deps")
	wantStatus(t, "base 1.0.0 on; top 1.0.0 on")

	// An update that needs a newer base brings it along, after asking.
	r.add("phuzle/alm-base", "v2.0.0", makePlugin(t, "base", "2.0.0", ""))
	r.add("phuzle/alm-top", "v2.0.0", makePlugin(t, "top", "2.0.0", `"requires":[{"name":"base","version":"2.0.0"}]`))
	failPlugins(t, "--yes", "update", "top")
	mustPlugins(t, "update", "top", "--yes")
	wantStatus(t, "base 2.0.0 on; top 2.0.0 on")
	failPlugins(t, "older than 2.0.0", "install", "base@v1.0.0")
	if out := mustPlugins(t, "update"); strings.Count(out, "is the latest") != 2 {
		t.Errorf("update with nothing new: %s", out)
	}
	if out := mustPlugins(t, "rm", "top"); !strings.Contains(out, "nothing needs base any more") {
		t.Errorf("rm says nothing about base: %s", out)
	}
	wantStatus(t, "base 2.0.0 on")

	// Two that need each other install, and come off together.
	r.add("phuzle/alm-ping", "v1", makePlugin(t, "ping", "1", `"requires":[{"name":"pong"}]`))
	r.add("phuzle/alm-pong", "v1", makePlugin(t, "pong", "1", `"requires":[{"name":"ping"}]`))
	mustPlugins(t, "install", "ping", "-y")
	mustPlugins(t, "rm", "ping", "pong")
	wantStatus(t, "base 2.0.0 on")
}

func TestPluginReleases(t *testing.T) {
	pluginTestEnv(t)
	r := newReleases(t)
	dir := makePlugin(t, "demo", "1.0.0", "")
	r.add("someone/tool", "v1.0.0", dir)
	failPlugins(t, "--yes", "install", "github.com/someone/tool") // not phuzle's: asks
	mustPlugins(t, "install", "github.com/someone/tool@v1.0.0", "-y")
	r.add("someone/tool", "v1.1.0", makePlugin(t, "demo", "1.1.0", ""))
	if out := mustPlugins(t, "update"); !strings.Contains(out, "stays at v1.0.0") {
		t.Errorf("a pinned plugin: %s", out)
	}
	mustPlugins(t, "install", "github.com/someone/tool")
	wantStatus(t, "demo 1.1.0 on")

	// A changed download, a missing build, and a file that would land outside.
	for p := range r.files {
		if strings.Contains(p, "v1.1.0") && strings.HasSuffix(p, ".tar.gz") {
			r.files[p] = append(r.files[p], 'x')
		}
	}
	mustPlugins(t, "rm", "demo")
	failPlugins(t, "checksum", "install", "github.com/someone/tool", "-y")
	r.latest["someone/tool"] = "v1.2.0"
	r.files["/someone/tool/releases/download/v1.2.0/checksums.txt"] = []byte("00  tool_other_cpu.tar.gz\n")
	failPlugins(t, "has no build for", "install", "github.com/someone/tool", "-y")
	failPlugins(t, "doesn't exist", "install", "github.com/someone/gone", "-y")
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: "../../../aliases.json", Mode: 0o644, Size: 2, Typeflag: tar.TypeReg})
	io.WriteString(tw, "{}")
	tw.Close()
	gz.Close()
	r.put("someone/tool", "v1.3.0", buf.Bytes())
	failPlugins(t, "outside its folder", "install", "github.com/someone/tool", "-y")
	if p, _ := storePath(); isFile(p) {
		t.Error("the archive wrote outside its folder")
	}
	wantStatus(t, "")
}

func TestPluginMCP(t *testing.T) {
	pluginTestEnv(t)
	mustPlugins(t, "install", makePlugin(t, "my-demo", "1.0.0", `"tools":[
		{"name":"look","description":"d","access":"read"},
		{"name":"change","description":"d","access":"write"},
		{"name":"unsaid","description":"d"},
		{"name":"broken","description":"d","access":"read"}]`))
	names := func(o mcpOptions) string {
		var out []string
		for _, x := range mcpTools(o) {
			if n, ok := strings.CutPrefix(x.Name, "alm_my_demo_"); ok {
				out = append(out, n)
			}
		}
		return strings.Join(out, " ")
	}
	if got := names(mcpOptions{}); got != "look change unsaid broken" {
		t.Errorf("tools: %s", got)
	}
	if got := names(mcpOptions{readOnly: true}); got != "look broken" {
		t.Errorf("--read-only leaves: %s", got)
	}
	if got := names(mcpOptions{noRun: true}); got != "look change broken" {
		t.Errorf("--no-run leaves: %s", got)
	}
	s := &mcpSession{t: t}
	s.call("alm_my_demo_look", map[string]any{"a": 1})
	s.call("alm_my_demo_broken", nil)
	got := s.replies()
	if text, isErr := toolText(t, got[1]); isErr || text != `look got {"a":1}` {
		t.Errorf("look: %q", text)
	}
	if text, isErr := toolText(t, got[2]); !isErr || !strings.Contains(text, "it broke") {
		t.Errorf("broken: %q %v", text, isErr)
	}
	mustPlugins(t, "disable", "my-demo")
	if got := names(mcpOptions{}); got != "" {
		t.Errorf("a disabled plugin has tools: %s", got)
	}
}

func TestVersionAtLeast(t *testing.T) {
	for _, c := range []struct {
		have, want string
		ok         bool
	}{{"1.2.3", "", true}, {"dev", "9", true}, {"0.10.0", "0.9.0", true}, {"v1.2", "1.2.0", true}, {"1.2.3", "1.2.4", false}, {"1.0.0-rc.1", "1.0", true}} {
		if got := versionAtLeast(c.have, c.want); got != c.ok {
			t.Errorf("versionAtLeast(%q, %q) = %v", c.have, c.want, got)
		}
	}
}
