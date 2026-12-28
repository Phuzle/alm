package main

import (
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// stdout runs f and returns what it printed.
func stdout(t *testing.T, f func() error) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	ferr := f()
	w.Close()
	os.Stdout = old
	out, _ := io.ReadAll(r)
	if ferr != nil {
		t.Fatalf("error: %v", ferr)
	}
	return string(out)
}

func listFixture(t *testing.T) {
	tempStore(t)
	for _, args := range [][]string{
		{"set", "-m", "status", "gs", "git", "status"},
		{"set", "brewup", "brew update && brew upgrade"},
		{"set", "-m", "a long note that goes on and on well past the column limit", "long", strings.Repeat("x", 80)},
	} {
		if err := run(args); err != nil {
			t.Fatal(err)
		}
	}
	src := t.TempDir() + "/deploy.sh"
	os.WriteFile(src, []byte("#!/bin/sh\necho hi\n"), 0o644)
	if err := run([]string{"script", "deploy", src}); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"disable", "brewup"}); err != nil {
		t.Fatal(err)
	}
}

func TestListTable(t *testing.T) {
	listFixture(t)
	out := stdout(t, func() error { return run([]string{"ls"}) })
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if !strings.HasPrefix(lines[0], "ALIAS") || !strings.Contains(lines[0], "TYPE") || !strings.HasSuffix(lines[0], "NOTE") || strings.Contains(lines[0], "STATUS") {
		t.Errorf("header = %q", lines[0])
	}
	if len(lines) != 4 { // header + 3 enabled
		t.Fatalf("ls:\n%s", out)
	}
	// Columns line up under the header.
	col := strings.Index(lines[0], "COMMAND")
	for _, l := range lines[1:] {
		if l[col-1] != ' ' || l[col] == ' ' {
			t.Errorf("misaligned: %q", l)
		}
	}
	if !strings.Contains(out, "deploy   script") || !strings.Contains(out, "deploy.sh") {
		t.Errorf("script row:\n%s", out)
	}
	if !strings.Contains(out, strings.Repeat("x", 59)+"…") || strings.Contains(out, strings.Repeat("x", 61)) {
		t.Errorf("command not truncated:\n%s", out)
	}
	if full := stdout(t, func() error { return run([]string{"ls", "--no-trunc"}) }); !strings.Contains(full, strings.Repeat("x", 80)) {
		t.Errorf("--no-trunc:\n%s", full)
	}
	all := stdout(t, func() error { return run([]string{"ls", "-a"}) })
	if !strings.Contains(all, "STATUS") || !strings.Contains(all, "disabled") {
		t.Errorf("ls -a:\n%s", all)
	}
}

func TestListFilter(t *testing.T) {
	listFixture(t)
	names := func(args ...string) []string {
		out := stdout(t, func() error { return run(append([]string{"ls", "-q"}, args...)) })
		return strings.Fields(out)
	}
	cases := []struct {
		args []string
		want []string
	}{
		{[]string{"-f", "type=script"}, []string{"deploy"}},
		{[]string{"--filter", "type=alias"}, []string{"gs", "long"}},
		{[]string{"--filter=status=disabled"}, []string{"brewup"}}, // status implies -a
		{[]string{"-f", "name=g*"}, []string{"gs"}},
		{[]string{"-f", "name=gs", "-f", "name=long"}, []string{"gs", "long"}}, // same key: OR
		{[]string{"-f", "type=alias", "-f", "note=status"}, []string{"gs"}},    // different keys: AND
		{[]string{"-a", "-f", "command=BREW"}, []string{"brewup"}},             // case-insensitive
		{[]string{"-f", "command=deploy.sh"}, []string{"deploy"}},              // script path
		{[]string{"-f", "lon"}, []string{"long"}},                              // bare word = name
	}
	for _, c := range cases {
		if got := names(c.args...); !reflect.DeepEqual(got, c.want) {
			t.Errorf("ls %q = %v, want %v", c.args, got, c.want)
		}
	}
	for _, bad := range []string{"size=1", "type=foo", "status=on"} {
		if err := run([]string{"ls", "-f", bad}); err == nil {
			t.Errorf("filter %q should fail", bad)
		}
	}
}

func TestListFormat(t *testing.T) {
	listFixture(t)
	ls := func(args ...string) string {
		return stdout(t, func() error { return run(append([]string{"ls"}, args...)) })
	}
	if got := ls("--format", "{{.Name}}={{.Type}}", "-f", "type=script"); got != "deploy=script\n" {
		t.Errorf("template = %q", got)
	}
	got := ls("--format", `table {{.Name}}\t{{.Status}}`, "-a")
	if want := "ALIAS    STATUS\nbrewup   disabled\ndeploy   enabled\ngs       enabled\nlong     enabled\n"; got != want {
		t.Errorf("table =\n%s\nwant\n%s", got, want)
	}
	if got := ls("--format", "json", "-f", "name=gs"); !strings.HasPrefix(got, `{"Name":"gs","Type":"alias","Status":"enabled","Command":"git status","Note":"status","Path":"","Created":"`) || strings.Count(got, "\n") != 1 {
		t.Errorf("json = %q", got)
	}
	if !strings.HasPrefix(ls("--format", "table"), "ALIAS") {
		t.Error("bare table format should print the default columns")
	}
	if err := run([]string{"ls", "--format", "{{.Nope}}"}); err == nil || !strings.Contains(err.Error(), ".Command") {
		t.Errorf("unknown field error = %v", err)
	}
}

func TestListLongSortReverse(t *testing.T) {
	listFixture(t)
	// Give each alias a distinct, known change time.
	s, _ := loadStore()
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for i, name := range []string{"long", "gs", "deploy", "brewup"} {
		s.Get(name).UpdatedAt = base.Add(time.Duration(i) * time.Hour)
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	names := func(args ...string) string {
		return strings.Join(strings.Fields(stdout(t, func() error { return run(append([]string{"ls", "-1"}, args...)) })), " ")
	}
	if got := names("-a"); got != "brewup deploy gs long" {
		t.Errorf("by name = %s", got)
	}
	if got := names("-at"); got != "brewup deploy gs long" {
		t.Errorf("-t = %s", got)
	}
	if got := names("-atr"); got != "long gs deploy brewup" {
		t.Errorf("-tr = %s", got)
	}
	if got := names("-ar"); got != "long gs deploy brewup" {
		t.Errorf("-r = %s", got)
	}
	out := stdout(t, func() error { return run([]string{"ls", "-ltrah"}) })
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if !strings.Contains(lines[0], "STATUS") || !strings.Contains(lines[0], "UPDATED") || !strings.HasPrefix(lines[1], "long") {
		t.Errorf("ls -ltrah:\n%s", out)
	}
	if !strings.Contains(out, "mo ago") && !strings.Contains(out, "y ago") {
		t.Errorf("-h should show relative times:\n%s", out)
	}
	if out := stdout(t, func() error { return run([]string{"ls", "-l"}) }); !strings.Contains(out, base.Local().Format("2006-01-02 15:04")) {
		t.Errorf("-l without -h shows dates:\n%s", out)
	}
	if out := stdout(t, func() error { return run([]string{"ls", "-h"}) }); strings.Contains(out, "usage:") {
		t.Error("ls -h must not print help")
	}
	if out := stdout(t, func() error { return run([]string{"ls", "--help"}) }); !strings.Contains(out, "usage:") {
		t.Error("ls --help must print help")
	}
}

func TestFormatTime(t *testing.T) {
	now := time.Now()
	for d, want := range map[time.Duration]string{0: "just now", 5 * time.Minute: "5m ago", 3 * time.Hour: "3h ago", 50 * time.Hour: "2d ago", 70 * 24 * time.Hour: "2mo ago", 800 * 24 * time.Hour: "2y ago"} {
		if got := formatTime(now.Add(-d), true); got != want {
			t.Errorf("%v → %q, want %q", d, got, want)
		}
	}
	if formatTime(time.Time{}, true) != "-" {
		t.Error("zero time should be -")
	}
}
