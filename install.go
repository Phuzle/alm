package main

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"
)

// `alm install` downloads the examples/ folder of the alm repo, lets you pick
// some, and saves each as a script alias, then runs its setup step.

const examplesRepo = "phuzle/alm"

// example is one examples/<name>/<name>.<ext> script.
type example struct {
	Name   string   `json:"name"`
	Alias  string   `json:"alias"`
	Desc   string   `json:"description"`
	File   string   `json:"file"`
	OS     []string `json:"os,omitempty"`
	Setup  []string `json:"setup,omitempty"`
	Needs  []string `json:"needs,omitempty"`
	Status string   `json:"status"`
	src    string
}

// Directives an example can carry, next to its # alm:complete lines:
//
//	# alm:name: colima-power     alias name to save it under (default: folder name)
//	# alm:os: darwin linux       platforms it works on (default: all)
//	# alm:setup: install         arguments to run once after saving
//	# alm:needs: docker curl     commands it expects on PATH (a warning only)
var exampleMetaRe = regexp.MustCompile(`(?m)^\s*#+\s*alm:(name|os|setup|needs)\s*:\s*(.*?)\s*$`)

func parseExample(name, file, src string) example {
	ex := example{Name: name, Alias: name, File: file, src: src}
	for _, m := range exampleMetaRe.FindAllStringSubmatch(src, -1) {
		f := strings.Fields(m[2])
		switch m[1] {
		case "name":
			if len(f) == 1 && validateName(f[0]) == nil {
				ex.Alias = f[0]
			}
		case "os":
			ex.OS = f
		case "setup":
			ex.Setup = f
		case "needs":
			ex.Needs = f
		}
	}
	ex.Desc = exampleDesc(name, src)
	return ex
}

// exampleDesc is the script's first comment line, without a leading
// "name — " (scripts start with "# ff — find a file …").
func exampleDesc(name, src string) string {
	for i, line := range strings.Split(src, "\n") {
		line = strings.TrimSpace(line)
		if i == 0 && strings.HasPrefix(line, "#!") {
			continue
		}
		if !strings.HasPrefix(line, "#") {
			return ""
		}
		line = strings.TrimSpace(strings.TrimLeft(line, "#"))
		if line == "" {
			continue
		}
		for _, sep := range []string{" — ", " - ", ": "} {
			if head, rest, ok := strings.Cut(line, sep); ok && !strings.Contains(head, " ") {
				line = rest
				break
			}
		}
		line = strings.TrimSuffix(line, ".")
		if r := []rune(line); len(r) > 0 {
			line = strings.ToUpper(string(r[0])) + string(r[1:])
		}
		return line
	}
	return ""
}

func (ex example) supported() bool {
	return len(ex.OS) == 0 || slices.Contains(ex.OS, runtime.GOOS)
}

func osLabel(oses []string) string {
	names := map[string]string{"darwin": "macOS", "linux": "Linux", "windows": "Windows"}
	var out []string
	for _, o := range oses {
		if n, ok := names[o]; ok {
			o = n
		}
		out = append(out, o)
	}
	return strings.Join(out, "/") + " only"
}

// status compares an example with what's saved under its alias name.
func (ex example) status(s *Store, as string) string {
	if !ex.supported() {
		return osLabel(ex.OS)
	}
	a := s.Get(as)
	switch {
	case a == nil:
		return ""
	case a.Script == nil:
		return "name taken"
	}
	if b, err := os.ReadFile(a.scriptFile()); err == nil && strings.ReplaceAll(string(b), "\r\n", "\n") == ex.src {
		return "installed"
	}
	return "update"
}

func examplesSource(from, ref string) string {
	if from == "" {
		from = os.Getenv("ALM_EXAMPLES_URL")
	}
	if from == "" {
		from = "https://codeload.github.com/" + examplesRepo + "/tar.gz/" + ref
	}
	return from
}

// fetchExamples reads examples from a repo tarball (URL or file) or from a
// local examples/ folder.
func fetchExamples(from string) ([]example, error) {
	var list []example
	var err error
	if fi, statErr := os.Stat(from); statErr == nil && fi.IsDir() {
		list, err = readExampleDir(from)
	} else {
		var r io.ReadCloser
		r, err = openSource(from)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		list, err = readExampleTar(r)
	}
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("no examples found in %s", from)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list, nil
}

func openSource(from string) (io.ReadCloser, error) {
	if !strings.HasPrefix(from, "http://") && !strings.HasPrefix(from, "https://") {
		return os.Open(strings.TrimPrefix(from, "file://"))
	}
	req, err := http.NewRequest("GET", from, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "alm/"+getVersion())
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("downloading examples: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("downloading examples from %s: %s", from, resp.Status)
	}
	return resp.Body, nil
}

const maxExampleSize = 1 << 20

// isExampleFile matches examples/<dir>/<dir>.<ext>.
func isExampleFile(dir, file string) bool {
	ext := path.Ext(file)
	return ext != "" && strings.TrimSuffix(file, ext) == dir && validateName(dir) == nil
}

func readExampleTar(r io.Reader) ([]example, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("reading examples archive: %w", err)
	}
	tr := tar.NewReader(gz)
	var list []example
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return list, nil
		}
		if err != nil {
			return nil, fmt.Errorf("reading examples archive: %w", err)
		}
		// GitHub tarballs hold <repo>-<ref>/examples/<dir>/<file>.
		parts := strings.Split(h.Name, "/")
		if h.Typeflag != tar.TypeReg || len(parts) != 4 || parts[1] != "examples" || !isExampleFile(parts[2], parts[3]) || h.Size > maxExampleSize {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(tr, maxExampleSize))
		if err != nil {
			return nil, err
		}
		list = append(list, parseExample(parts[2], parts[3], strings.ReplaceAll(string(b), "\r\n", "\n")))
	}
}

func readExampleDir(dir string) ([]example, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var list []example
	for _, d := range entries {
		if !d.IsDir() {
			continue
		}
		files, _ := os.ReadDir(filepath.Join(dir, d.Name()))
		for _, f := range files {
			if f.IsDir() || !isExampleFile(d.Name(), f.Name()) {
				continue
			}
			b, err := os.ReadFile(filepath.Join(dir, d.Name(), f.Name()))
			if err != nil || len(b) > maxExampleSize {
				continue
			}
			list = append(list, parseExample(d.Name(), f.Name(), strings.ReplaceAll(string(b), "\r\n", "\n")))
		}
	}
	return list, nil
}

const installOpts = commonOpts + "--all -l,--list -f,--force --no-setup -a,--as= --ref= --from= "

// listsExamples: alm install ls, --list or --json only look.
func listsExamples(c *command, args []string) bool {
	return c.name == "install" && (len(args) > 0 && verb(args[0], "ls") == "ls" || slices.Contains(args, "--list") || slices.Contains(args, "-l") || slices.Contains(args, "--json"))
}

func cmdInstall(args []string) error {
	if len(args) > 0 && verb(args[0], "ls") == "ls" {
		return listExamples(args[1:])
	}
	p, err := parseArgs("install", installOpts+"--json --filter= --format= --no-trunc", args, false)
	if err != nil {
		return err
	}
	if p.has("list") || p.has("json") { // the same as alm install ls
		var ls []string
		for _, k := range []string{"ref", "from", "filter", "format"} {
			for _, v := range p.opts[k] {
				ls = append(ls, "--"+k+"="+v)
			}
		}
		for _, k := range []string{"json", "quiet", "no-trunc"} {
			if p.has(k) {
				ls = append(ls, "--"+k)
			}
		}
		return listExamples(ls)
	}
	for _, k := range []string{"filter", "format", "no-trunc"} {
		if p.has(k) {
			return fmt.Errorf("--%s goes with ls: alm install ls --%s", k, k)
		}
	}
	return quietly(p.has("quiet"), func() error { return installExamples(p) })
}

var exampleList = &listSpec{
	cmd: "install ls", active: "the examples you can install", off: "for another system", empty: "no examples found",
	cols: []listCol{
		{name: "Name", head: "NAME"},
		{name: "Alias", head: "ALIAS"},
		{name: "Status", head: "STATUS"},
		{name: "Description", head: "DESCRIPTION", max: 90},
		{name: "OS", head: "OS", show: colLong},
		{name: "Needs", head: "NEEDS", show: colLong},
	},
	keys: map[string]string{"note": "description"},
}

// loadExamples reads the examples and how each stands here.
func loadExamples(from, ref string) ([]example, error) {
	if ref == "" {
		ref = "main"
	}
	list, err := fetchExamples(examplesSource(from, ref))
	if err != nil {
		return nil, err
	}
	s, err := loadStore()
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i].Status = list[i].status(s, list[i].Alias)
	}
	return list, nil
}

func listExamples(args []string) error {
	var from, ref string
	args, from = takeOption(args, "--from")
	args, ref = takeOption(args, "--ref")
	o, err := exampleList.parse(args)
	if o == nil {
		return err
	}
	list, err := loadExamples(from, ref)
	if err != nil {
		return err
	}
	return runList(exampleList, o, exampleItems(list))
}

func exampleItems(list []example) (items []listItem) {
	for _, ex := range list {
		items = append(items, listItem{active: ex.supported(), json: ex, vals: map[string]string{"Name": ex.Name, "Alias": ex.Alias,
			"Status": ex.Status, "Description": ex.Desc, "OS": strings.Join(ex.OS, ", "), "Needs": strings.Join(ex.Needs, ", ")}})
	}
	return items
}

// takeOption takes --name VALUE or --name=VALUE out of args.
func takeOption(args []string, name string) (rest []string, val string) {
	for i := 0; i < len(args); i++ {
		if v, ok := strings.CutPrefix(args[i], name+"="); ok {
			val = v
		} else if args[i] == name && i+1 < len(args) {
			i++
			val = args[i]
		} else {
			rest = append(rest, args[i])
		}
	}
	return rest, val
}

func installExamples(p *parsedArgs) error {
	names, all, force, noSetup, as := p.pos, p.has("all"), p.has("force"), p.has("no-setup"), p.get("as")
	if as != "" {
		if err := validateName(as); err != nil {
			return err
		}
		if all || len(names) != 1 {
			return errors.New("--as names one example: alm install <example> --as <name>")
		}
	}

	list, err := loadExamples(p.get("from"), p.get("ref"))
	if err != nil {
		return err
	}
	interactive := isTTY(os.Stdin) && isTTY(os.Stderr)
	if len(names) == 0 && !all && !interactive {
		exampleList.printTable(exampleItems(list), &listOpts{trunc: true})
		return errors.New("name the examples to install (alm install ff dbstudio), or run it in a terminal to pick")
	}

	var picked []example
	switch {
	case all:
		for _, ex := range list {
			if ex.supported() {
				picked = append(picked, ex)
			}
		}
	case len(names) > 0:
		for _, n := range names {
			i := slices.IndexFunc(list, func(ex example) bool { return ex.Name == n || ex.Alias == n })
			if i < 0 {
				return fmt.Errorf("no example named %q (see `alm install ls`; for a plugin: alm plugins install %s)", n, n)
			}
			if !list[i].supported() && !force {
				return fmt.Errorf("%s is %s (use --force to install it anyway)", n, osLabel(list[i].OS))
			}
			picked = append(picked, list[i])
		}
	default:
		picked, err = pickExamples(list)
		if err != nil {
			return err
		}
		if picked == nil {
			fmt.Fprintln(os.Stderr, dim("nothing installed"))
			return nil
		}
	}

	var failed []string
	for _, ex := range picked {
		alias := ex.Alias
		if as != "" {
			alias = as
		}
		if err := installExample(ex, alias, force, noSetup); err != nil {
			fmt.Fprintf(os.Stderr, "%s %s: %v\n", red("✗"), ex.Name, err)
			failed = append(failed, ex.Name)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("could not install %s", strings.Join(failed, ", "))
	}
	return nil
}

// installExample saves one example as a script alias and runs its setup.
func installExample(ex example, alias string, force, noSetup bool) error {
	s, err := loadStore()
	if err != nil {
		return err
	}
	switch ex.status(s, alias) {
	case "name taken":
		if !force {
			return fmt.Errorf("%q is already an alias for %q (use --as <name>, or --force to replace it)", alias, s.Get(alias).Command)
		}
	case "installed":
		if !force {
			fmt.Printf("%s %s %s\n", dim("="), cyan(alias), dim("is up to date"))
			return nil
		}
	}
	if s.Get(alias) != nil && s.Get(alias).Script == nil {
		// Replacing a plain alias: drop it so cmdScript saves a fresh script.
		s.Remove(alias)
		if err := s.Save(); err != nil {
			return err
		}
	}

	dir, err := os.MkdirTemp("", "alm-install-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	tmp := filepath.Join(dir, ex.File)
	if err := os.WriteFile(tmp, []byte(ex.src), 0o755); err != nil {
		return err
	}
	if err := cmdScript([]string{"-m", ex.Desc, alias, tmp}); err != nil {
		return err
	}

	var missing []string
	for _, n := range ex.Needs {
		if _, err := exec.LookPath(n); err != nil {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		fmt.Fprintf(os.Stderr, "%s %s needs %s, which isn't on your PATH\n", yellow("note:"), alias, strings.Join(missing, ", "))
	}

	if len(ex.Setup) == 0 {
		return nil
	}
	setup := "alm run " + alias + " " + strings.Join(ex.Setup, " ")
	if noSetup {
		fmt.Println(dim("  setup skipped; run it later with: " + setup))
		return nil
	}
	fmt.Println(dim("  setting up: " + setup))
	self, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(self, append([]string{"run", alias}, ex.Setup...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("saved, but setup failed (%v); retry with: %s", err, setup)
	}
	return nil
}

// --- picker -----------------------------------------------------------------

type picker struct {
	items  []example
	sel    []bool
	cur    int
	top    int
	msg    string
	height int
}

func newPicker(items []example) *picker {
	p := &picker{items: items, sel: make([]bool, len(items))}
	for p.cur < len(items)-1 && !items[p.cur].supported() {
		p.cur++
	}
	return p
}

// key applies one key and reports whether the picker is done or cancelled.
func (p *picker) key(k string) (done, cancel bool) {
	p.msg = ""
	n := len(p.items)
	switch k {
	case "up":
		p.cur = (p.cur - 1 + n) % n
	case "down":
		p.cur = (p.cur + 1) % n
	case "home":
		p.cur = 0
	case "end":
		p.cur = n - 1
	case "space":
		if !p.items[p.cur].supported() {
			p.msg = p.items[p.cur].Name + " is " + osLabel(p.items[p.cur].OS)
			break
		}
		p.sel[p.cur] = !p.sel[p.cur]
	case "all":
		any := false
		for i, ex := range p.items {
			if ex.supported() && !p.sel[i] {
				any = true
			}
		}
		for i, ex := range p.items {
			p.sel[i] = any && ex.supported()
		}
	case "enter":
		if slices.Contains(p.sel, true) {
			return true, false
		}
		if !p.items[p.cur].supported() {
			p.msg = p.items[p.cur].Name + " is " + osLabel(p.items[p.cur].OS)
			break
		}
		p.sel[p.cur] = true
		return true, false
	case "cancel":
		return false, true
	}
	return false, false
}

func (p *picker) picked() []example {
	var out []example
	for i, ex := range p.items {
		if p.sel[i] {
			out = append(out, ex)
		}
	}
	return out
}

// parseKeys turns raw terminal input into key names.
func parseKeys(b []byte) []string {
	var keys []string
	for i := 0; i < len(b); i++ {
		switch c := b[i]; c {
		case 0x1b:
			if i+2 < len(b) && (b[i+1] == '[' || b[i+1] == 'O') {
				j, num := i+2, ""
				for j < len(b) && (b[j] >= '0' && b[j] <= '9' || b[j] == ';') {
					num += string(b[j])
					j++
				}
				if j >= len(b) {
					i = j
					continue
				}
				final := b[j]
				i = j
				if final == '~' {
					switch num {
					case "1", "7":
						keys = append(keys, "home")
					case "4", "8":
						keys = append(keys, "end")
					}
					continue
				}
				switch final {
				case 'A':
					keys = append(keys, "up")
				case 'B':
					keys = append(keys, "down")
				case 'H':
					keys = append(keys, "home")
				case 'F':
					keys = append(keys, "end")
				}
				continue
			}
			keys = append(keys, "cancel")
		case ' ', '\t', 'x':
			keys = append(keys, "space")
		case '\r', '\n':
			keys = append(keys, "enter")
		case 'k', 0x10: // ctrl-p
			keys = append(keys, "up")
		case 'j', 0x0e: // ctrl-n
			keys = append(keys, "down")
		case 'g':
			keys = append(keys, "home")
		case 'G':
			keys = append(keys, "end")
		case 'a', 0x01:
			keys = append(keys, "all")
		case 'q', 0x03, 0x04: // ctrl-c, ctrl-d
			keys = append(keys, "cancel")
		}
	}
	return keys
}

// render draws the picker as lines that fit width columns.
func (p *picker) render(width int) []string {
	if width < 40 {
		width = 40
	}
	on, off, arrow := "●", "○", "›"
	if runtime.GOOS == "windows" {
		on, off, arrow = "[x]", "[ ]", ">"
	}
	nameW := 0
	for _, ex := range p.items {
		nameW = max(nameW, len([]rune(ex.Alias)))
	}
	count := 0
	for _, s := range p.sel {
		if s {
			count++
		}
	}
	head := bold("Install alm examples")
	if count > 0 {
		head += " " + cyan(fmt.Sprintf("(%d selected)", count))
	}
	lines := []string{head, dim("↑/↓ move · space select · a all · enter install · esc cancel"), ""}

	h := p.height
	if h <= 0 || h > len(p.items) {
		h = len(p.items)
	}
	if p.cur < p.top {
		p.top = p.cur
	}
	if p.cur >= p.top+h {
		p.top = p.cur - h + 1
	}
	for i := p.top; i < p.top+h; i++ {
		ex := p.items[i]
		mark := off
		if p.sel[i] {
			mark = green(on)
		}
		ptr := " "
		if i == p.cur {
			ptr = cyan(arrow)
		}
		note := ex.Status
		if !ex.supported() {
			note = osLabel(ex.OS)
		}
		if note == "installed" && p.sel[i] {
			note = "reinstall"
		}
		name := padRight(ex.Alias, nameW)
		room := width - 2 - len([]rune(off)) - 1 - nameW - 2 - len([]rune(note)) - 2
		desc := truncRunes(ex.Desc, room)
		row := fmt.Sprintf("%s %s %s  %s", ptr, mark, name, desc)
		switch {
		case !ex.supported():
			row = fmt.Sprintf("%s %s %s  %s", ptr, dim(off), dim(name), dim(desc))
		case i == p.cur:
			row = fmt.Sprintf("%s %s %s  %s", ptr, mark, bold(name), desc)
		}
		if note != "" {
			pad := width - 2 - len([]rune(off)) - 1 - nameW - 2 - len([]rune(desc)) - len([]rune(note)) - 1
			row += strings.Repeat(" ", max(pad, 2)) + noteColor(note)
		}
		lines = append(lines, row)
	}
	if h < len(p.items) {
		lines = append(lines, dim(fmt.Sprintf("  %d–%d of %d", p.top+1, p.top+h, len(p.items))))
	}
	if p.msg != "" {
		lines = append(lines, "", yellow(p.msg))
	}
	return lines
}

func noteColor(n string) string {
	switch n {
	case "installed":
		return green(n)
	case "update", "reinstall":
		return yellow(n)
	case "name taken":
		return red(n)
	}
	return dim(n)
}

func padRight(s string, w int) string {
	return s + strings.Repeat(" ", max(w-len([]rune(s)), 0))
}

func truncRunes(s string, w int) string {
	r := []rune(s)
	if w <= 1 {
		return ""
	}
	if len(r) <= w {
		return s
	}
	return strings.TrimRight(string(r[:w-1]), " ") + "…"
}

// pickExamples shows the picker on the terminal; nil means cancelled.
func pickExamples(list []example) ([]example, error) {
	restore, err := rawTerminal(os.Stdin)
	if err != nil {
		return nil, fmt.Errorf("can't read keys from this terminal (%v); name the examples instead: alm install ff", err)
	}
	defer restore()
	out := os.Stderr
	p := newPicker(list)
	cols, rows := terminalSize(os.Stderr)
	if cols <= 0 {
		cols = 80
	}
	if rows > 0 {
		p.height = max(rows-6, 3)
	}
	fmt.Fprint(out, "\x1b[?25l")
	defer fmt.Fprint(out, "\x1b[?25h")
	drawn := 0
	draw := func(lines []string) {
		if drawn > 0 {
			fmt.Fprintf(out, "\x1b[%dA", drawn)
		}
		fmt.Fprint(out, "\r\x1b[J")
		for _, l := range lines {
			fmt.Fprint(out, l, "\r\n")
		}
		drawn = len(lines)
	}
	draw(p.render(cols))
	buf := make([]byte, 64)
	for {
		n, err := os.Stdin.Read(buf)
		if err != nil {
			draw(nil)
			return nil, err
		}
		for _, k := range parseKeys(buf[:n]) {
			done, cancel := p.key(k)
			if cancel {
				draw(nil)
				return nil, nil
			}
			if done {
				draw(nil)
				return p.picked(), nil
			}
		}
		draw(p.render(cols))
	}
}
