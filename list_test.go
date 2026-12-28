package main

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

var allLists = []*listSpec{aliasList, serverList, proxyLinks, pluginsList, exampleList, detectList}

// Every ls takes the same options and handles them the same way.
func TestListsAreAlike(t *testing.T) {
	for _, s := range allLists {
		on := map[string]string{"Name": "web", "URL": "web"}
		off := map[string]string{"Name": "db", "URL": "db"}
		for _, c := range s.cols {
			for _, m := range []map[string]string{on, off} {
				if m[c.name] == "" {
					m[c.name] = "x"
				}
			}
		}
		now := time.Now()
		items := []listItem{{vals: off, when: now.Add(-time.Hour), json: off}, {vals: on, active: true, when: now, json: on}}
		list := func(args ...string) string {
			t.Helper()
			return stdout(t, func() error {
				o, err := s.parse(args)
				if err != nil {
					return err
				}
				return runList(s, o, items)
			})
		}
		for args, want := range map[string]string{
			"-q": "web", "-qa": "db web", "-a -1": "db web", "-d -q": "db", "--inactive --names": "db", "-qat": "web db", "-qar": "web db",
			"-qa -f name=d*": "db", "-qa -f web": "web", "-q --filter=db": "", "-a --format={{.Name}}": "db web", "--format {{.Name}}": "web",
			"--all --quiet --reverse": "web db",
		} {
			if got := strings.Join(strings.Fields(list(strings.Fields(args)...)), " "); got != want {
				t.Errorf("%s %s = %q, want %q", s.cmd, args, got, want)
			}
		}
		var rows []map[string]string
		if err := json.Unmarshal([]byte(list("--json")), &rows); err != nil || len(rows) != 1 || rows[0]["Name"] != "web" {
			t.Errorf("%s --json: %v %v", s.cmd, rows, err)
		}
		if got := strings.TrimSpace(list("--json", "-f", "name=none")); got != "[]" {
			t.Errorf("%s --json with nothing = %q", s.cmd, got)
		}
		if got := list("--format", "json", "-a"); strings.Count(got, "\n") != 2 || !json.Valid([]byte(strings.SplitN(got, "\n", 2)[0])) {
			t.Errorf("%s --format json = %q", s.cmd, got)
		}
		if got := list(); !strings.Contains(got, "web") || strings.Contains(got, "db") {
			t.Errorf("%s: a plain ls should show only what's active:\n%s", s.cmd, got)
		}
		help := stdout(t, func() error { _, err := s.parse([]string{"--help"}); return err })
		for _, w := range []string{"usage: alm " + s.cmd, "--all", "--filter", "--format", ".Name"} {
			if !strings.Contains(help, w) {
				t.Errorf("%s --help lacks %q", s.cmd, w)
			}
		}
		for _, bad := range [][]string{{"--nope"}, {"-z"}, {"web"}, {"-f", "nope=1"}, {"--format"}, {"--json=1"}} {
			if _, err := s.parse(bad); err == nil {
				t.Errorf("%s %q was accepted", s.cmd, bad)
			}
		}
	}
}

func TestParseArgs(t *testing.T) {
	p, err := parseArgs("x", "-f,--force -n,--name= --release? -t", []string{"a", "-ft", "--name", "n1", "-n=n2", "--release", "b", "--release=v1", "--", "-f"}, false)
	if err != nil || !reflect.DeepEqual(p.pos, []string{"a", "b", "-f"}) || p.get("name") != "n2" || len(p.opts["name"]) != 2 ||
		!p.has("force") || !p.has("t") || !reflect.DeepEqual(p.opts["release"], []string{"true", "v1"}) {
		t.Errorf("%+v %v", p, err)
	}
	for _, bad := range [][]string{{"--no"}, {"-x"}, {"-fx"}, {"--name"}, {"-nf"}, {"--force=1"}} {
		if _, err := parseArgs("x", "-f,--force -n,--name=", bad, false); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	if p, err := parseArgs("x", "-m=", []string{"-m", "n", "ll", "ls", "-la"}, true); err != nil || !reflect.DeepEqual(p.pos, []string{"ll", "ls", "-la"}) {
		t.Errorf("after the first argument nothing is an option: %+v %v", p, err)
	}
}

// Unknown options used to be ignored.
func TestUnknownOptionsFail(t *testing.T) {
	tempStore(t)
	serveTestEnv(t)
	proxyTestEnv(t)
	for _, c := range []string{"ls --nope", "rm --nope x", "enable --nope x", "disable -z x", "rename --nope a b", "show --nope x", "import --nope", "set --nope a b",
		"script --nope a", "install --nope", "install ls --nope", "serve ls --nope", "serve stop --port 1", "serve logs --all", "serve prune --nope", "proxy ls --nope",
		"proxy stop --group g", "proxy status --take x", "plugins ls --nope", "plugins enable --purge x", "plugins --nope"} {
		if err := run(strings.Fields(c)); err == nil || strings.Contains(err.Error(), "no alias") {
			t.Errorf("alm %s: %v", c, err)
		}
	}
}

func TestQuietAndVerbs(t *testing.T) {
	listFixture(t)
	for _, c := range []string{"disable -q gs", "enable --quiet -y gs", "rename -q gs st", "rm -qy st", "set -q -m note zz echo hi"} {
		if out := stdout(t, func() error { return run(strings.Fields(c)) }); out != "" {
			t.Errorf("alm %s printed %q", c, out)
		}
	}
	if got := stdout(t, func() error { return run([]string{"show", "zz"}) }); got != "echo hi\n" {
		t.Errorf("after set -q: %q", got)
	}
	if sayNothing {
		t.Error("-q outlived its command")
	}
	for word, want := range map[string]string{"list": "ls", "delete": "rm", "uninstall": "rm", "log": "logs", "web": "web"} {
		if got := verb(word, "ls", "rm", "logs"); got != want {
			t.Errorf("verb(%s) = %s", word, got)
		}
	}
	if verb("remove", "ls") != "remove" {
		t.Error("a word for a subcommand that isn't there")
	}
}

// A plugin made for an older alm reads every link from ls --json.
func TestListJSONInAPlugin(t *testing.T) {
	proxyTestEnv(t)
	if _, err := updateProxyState(func(st *proxyState) error {
		st.Routes = []proxyRoute{{Host: "down.test", Source: "port", Target: "1", Added: time.Now()}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	hosts := func(env string, args ...string) []string {
		cmd := almCmd(append([]string{"proxy", "ls"}, args...)...)
		if cmd.Env == nil {
			cmd.Env = os.Environ()
		}
		cmd.Env = append(cmd.Env, env)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		var rows []struct{ Host string }
		if err := json.Unmarshal(out, &rows); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		got := []string{}
		for _, r := range rows {
			got = append(got, r.Host)
		}
		return got
	}
	if got := hosts("ALM_PLUGIN_NAME=preview", "--json"); !slices.Equal(got, []string{"down.test"}) {
		t.Errorf("in a plugin: %v", got)
	}
	if got := hosts("X=1", "--json"); len(got) != 0 {
		t.Errorf("elsewhere: %v", got)
	}
	if got := hosts("X=1", "-d", "--json"); len(got) != 1 {
		t.Errorf("-d: %v", got)
	}
}
