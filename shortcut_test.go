package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestShortcutScript(t *testing.T) {
	if got := shortcutScript("/opt/homebrew/bin/alm", []string{"serve", "dev", "my app"}, false); got != `'/opt/homebrew/bin/alm' run 'serve' 'dev' 'my app' 2>&1` {
		t.Errorf("fixed = %s", got)
	}
	if got := shortcutScript("/x/alm", []string{"nosleep", "for"}, true); !strings.HasSuffix(got, `'for' "$1" 2>&1`) {
		t.Errorf("asked = %s", got)
	}
}

func TestShortcutPlist(t *testing.T) {
	p := shortcutPlist(`alm run x "$1" 2>&1 <&>`, "For how long?", true)
	for _, want := range []string{
		"<key>WFWorkflowActions</key>",
		"is.workflow.actions.ask", "<string>For how long?</string>",
		"is.workflow.actions.runshellscript", "<string>as arguments</string>",
		"is.workflow.actions.showresult",
		"alm run x &#34;$1&#34; 2&gt;&amp;1 &lt;&amp;&gt;", // escaped
	} {
		if !strings.Contains(p, want) {
			t.Errorf("plist missing %q", want)
		}
	}
	if q := shortcutPlist("alm run x", "", false); strings.Contains(q, "actions.ask") || strings.Contains(q, "showresult") {
		t.Error("no ask and --silent should leave out those actions")
	}
}

func TestDiscoverShortcuts(t *testing.T) {
	tempStore(t)
	t.Setenv("ALM_TEST_CLI", "1")
	src := filepath.Join(t.TempDir(), "nap.sh")
	os.WriteFile(src, []byte("#!/bin/sh\n# alm:complete: on[Stay awake] off for[For a while] --help help\n# alm:complete for: 30m 1h\necho\n"), 0o644)
	if err := run([]string{"script", "-m", "naps", "nap", src}); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"set", "gs", "git status"}); err != nil {
		t.Fatal(err)
	}
	st, _ := loadStore()
	specs := discoverShortcuts(*st.Get("nap"))
	var got []string
	for _, s := range specs {
		got = append(got, s.title+"|"+s.desc+"|"+s.ask+"|"+strings.Join(s.hints, ","))
	}
	want := []string{"nap|naps||", "nap on|Stay awake||", "nap off|||", "nap for|For a while|For how long?|30m,1h"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("specs:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if g := discoverShortcuts(*st.Get("gs")); len(g) != 1 || g[0].title != "gs" {
		t.Errorf("plain alias = %v", g)
	}
}
