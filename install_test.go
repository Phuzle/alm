package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const ffSrc = "#!/usr/bin/env bash\n# ff — find a file by name.\n#\n#   ff NAME\n# alm:complete: cd path\necho ff \"$@\"\n"
const colimaSrc = "#!/usr/bin/env bash\n# Resize the Colima VM.\n# alm:name: colima-power\n# alm:os: plan9\n# alm:needs: colima-not-here\necho colima\n"
const copySrc = "#!/usr/bin/env bash\n# copypath: copy paths\n# alm:setup: install --key=none\necho copy\n"

func writeExamples(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, src := range map[string]string{"ff": ffSrc, "colima": colimaSrc, "copypath": copySrc} {
		os.MkdirAll(filepath.Join(dir, name), 0o755)
		os.WriteFile(filepath.Join(dir, name, name+".sh"), []byte(src), 0o644)
	}
	os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Examples"), 0o644)
	os.WriteFile(filepath.Join(dir, "ff", "notes.txt"), []byte("not a script"), 0o644)
	return dir
}

func TestParseExample(t *testing.T) {
	ff := parseExample("ff", "ff.sh", ffSrc)
	if ff.Desc != "Find a file by name" || ff.Alias != "ff" || !ff.supported() {
		t.Errorf("ff = %+v", ff)
	}
	c := parseExample("colima", "colima.sh", colimaSrc)
	if c.Alias != "colima-power" || c.supported() || c.Needs[0] != "colima-not-here" || c.Desc != "Resize the Colima VM" {
		t.Errorf("colima = %+v", c)
	}
	if got := osLabel([]string{"darwin", "linux"}); got != "macOS/Linux only" {
		t.Errorf("osLabel = %q", got)
	}
	cp := parseExample("copypath", "copypath.sh", copySrc)
	if strings.Join(cp.Setup, " ") != "install --key=none" || cp.Desc != "Copy paths" {
		t.Errorf("copypath = %+v", cp)
	}
}

func TestReadExampleTar(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	add := func(name, body string) {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg})
		tw.Write([]byte(body))
	}
	tw.WriteHeader(&tar.Header{Name: "alm-main/examples/ff/", Typeflag: tar.TypeDir, Mode: 0o755})
	add("alm-main/examples/ff/ff.sh", ffSrc)
	add("alm-main/examples/ff/helper.sh", "echo no")
	add("alm-main/examples/README.md", "# no")
	add("alm-main/main.go", "package main")
	add("alm-main/examples/copypath/copypath.sh", copySrc)
	tw.Close()
	gz.Close()
	f := filepath.Join(t.TempDir(), "main.tar.gz")
	os.WriteFile(f, buf.Bytes(), 0o644)
	list, err := fetchExamples(f)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Name != "copypath" || list[1].Name != "ff" || list[1].src != ffSrc {
		t.Errorf("list = %+v", list)
	}
	if _, err := fetchExamples(t.TempDir()); err == nil {
		t.Error("empty folder should be an error")
	}
}

func TestInstallFromDir(t *testing.T) {
	tempStore(t)
	dir := writeExamples(t)
	if err := run([]string{"install", "--from", dir, "ff", "--no-setup"}); err != nil {
		t.Fatal(err)
	}
	s, _ := loadStore()
	a := s.Get("ff")
	if a == nil || a.Script == nil || a.Description != "Find a file by name" {
		t.Fatalf("ff = %+v", a)
	}
	b, _ := os.ReadFile(a.scriptFile())
	if string(b) != ffSrc {
		t.Errorf("saved script = %q", b)
	}

	list, _ := fetchExamples(dir)
	st := map[string]string{}
	for _, ex := range list {
		st[ex.Name] = ex.status(s, ex.Alias)
	}
	if st["ff"] != "installed" || st["copypath"] != "" || st["colima"] != "plan9 only" {
		t.Errorf("status = %v", st)
	}

	// A wrong-OS example needs --force; it saves under its alm:name.
	if err := run([]string{"install", "--from", dir, "colima"}); err == nil {
		t.Error("colima should be refused on this OS")
	}
	if err := run([]string{"install", "--from", dir, "--force", "colima"}); err != nil {
		t.Fatal(err)
	}
	s, _ = loadStore()
	if s.Get("colima-power") == nil || s.Get("colima") != nil {
		t.Error("colima should be saved as colima-power")
	}

	// A plain alias with the same name is kept unless --as or --force.
	run([]string{"set", "copypath", "echo mine"})
	if err := run([]string{"install", "--from", dir, "copypath", "--no-setup"}); err == nil {
		t.Error("should refuse to replace a plain alias")
	}
	if err := run([]string{"install", "--from", dir, "copypath", "--as", "cpath", "--no-setup"}); err != nil {
		t.Fatal(err)
	}
	s, _ = loadStore()
	if s.Get("copypath").Command != "echo mine" || s.Get("cpath").Script == nil {
		t.Error("--as should save under the new name and keep the plain alias")
	}
	if err := run([]string{"install", "--from", dir, "nope"}); err == nil {
		t.Error("unknown example should be an error")
	}
	if err := run([]string{"install", "--from", dir, "--as", "x", "ff", "copypath"}); err == nil {
		t.Error("--as with two examples should be an error")
	}
	if err := run([]string{"install", "--from", dir, "--list"}); err != nil {
		t.Error(err)
	}
}

func TestPickerKeys(t *testing.T) {
	keys := parseKeys([]byte("\x1b[A\x1b[B\x1bOB \r\x1b[1~\x1b[4~jkaq\x03\x1b"))
	want := "up down down space enter home end down up all cancel cancel cancel"
	if got := strings.Join(keys, " "); got != want {
		t.Errorf("keys = %q", got)
	}

	list := []example{
		parseExample("a", "a.sh", "# a — first\n"),
		parseExample("b", "b.sh", "# b — wrong os\n# alm:os: plan9\n"),
		parseExample("c", "c.sh", "# c — third\n"),
	}
	p := newPicker(list)
	p.key("down")
	if p.key("space"); p.sel[1] || p.msg == "" {
		t.Error("an unsupported item can't be selected")
	}
	p.key("down")
	p.key("space")
	p.key("up")
	p.key("up")
	if p.cur != 0 {
		t.Errorf("cur = %d", p.cur)
	}
	p.key("up") // wraps
	if p.cur != 2 {
		t.Errorf("wrap: cur = %d", p.cur)
	}
	if done, _ := p.key("enter"); !done || len(p.picked()) != 1 || p.picked()[0].Name != "c" {
		t.Errorf("picked = %+v", p.picked())
	}

	p = newPicker(list)
	p.key("all")
	if got := len(p.picked()); got != 2 {
		t.Errorf("all picked %d", got)
	}
	p.key("all")
	if len(p.picked()) != 0 {
		t.Error("second 'a' should clear")
	}
	// Enter with nothing selected takes the highlighted one.
	if done, _ := p.key("enter"); !done || p.picked()[0].Name != "a" {
		t.Error("enter should pick the highlighted item")
	}
	if _, cancel := newPicker(list).key("cancel"); !cancel {
		t.Error("cancel")
	}

	p = newPicker(list)
	p.height = 2
	p.key("end")
	lines := p.render(60)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "2–3 of 3") || strings.Contains(joined, "first") || !strings.Contains(joined, "plan9 only") {
		t.Errorf("render:\n%s", joined)
	}
	for _, l := range lines {
		if n := len([]rune(l)); n > 60 && runtime.GOOS != "windows" {
			t.Errorf("line too wide (%d): %q", n, l)
		}
	}
}
