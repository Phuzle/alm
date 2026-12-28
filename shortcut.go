package main

// `alm shortcut` turns an alias into a macOS Shortcuts shortcut, so Siri (or
// the menu bar, a keyboard shortcut, an automation) can run it: "Hey Siri,
// keep Mac awake" → `alm run nosleep on`.

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// shortcutSpec is one shortcut to make: Siri phrase → alm run WORDS… [ASKED].
type shortcutSpec struct {
	title string   // the shortcut's name, which is also what you say to Siri
	words []string // alias name and fixed arguments
	desc  string
	ask   string   // when set, Siri asks this and passes the answer as the last argument
	hints []string // known values for the asked argument
}

func cmdShortcut(args []string) error {
	// alm's own flags may go anywhere; everything else (and all after --)
	// is the alias name and its arguments, so `alm shortcut serve dev -y` works.
	flags, pos := map[string]string{}, []string{}
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--":
			pos = append(pos, args[i+1:]...)
			i = len(args)
		case (a == "-t" || a == "--title" || a == "-o" || a == "--out" || a == "--ask") && i+1 < len(args):
			flags[map[string]string{"-t": "title", "--title": "title", "-o": "out", "--out": "out", "--ask": "ask"}[a]] = args[i+1]
			i++
		case strings.HasPrefix(a, "--title="), strings.HasPrefix(a, "--out="), strings.HasPrefix(a, "--ask="):
			k, v, _ := strings.Cut(strings.TrimPrefix(a, "--"), "=")
			flags[k] = v
		case a == "--silent" || a == "--no-open" || a == "--yes" || a == "--all":
			flags[strings.TrimPrefix(a, "--")] = "true"
		case a == "-y" && len(pos) <= 1:
			flags["yes"] = "true"
		default:
			pos = append(pos, a)
		}
	}
	if len(pos) == 0 {
		return errors.New("usage: alm shortcuts <name> [-y] [-o folder]   (one per command, asks for each Siri phrase)\n       alm shortcuts <name> <args...> -t \"Siri phrase\" [--ask \"Which one?\"]   (one shortcut)")
	}
	s, err := loadStore()
	if err != nil {
		return err
	}
	a := s.Get(pos[0])
	if a == nil {
		return fmt.Errorf("no alias named %q", pos[0])
	}
	if runtime.GOOS != "darwin" {
		return errors.New("Shortcuts and Siri are macOS only")
	}

	var specs []shortcutSpec
	if len(pos) > 1 || flags["title"] != "" {
		title := flags["title"]
		if title == "" {
			title = strings.Join(pos, " ")
		}
		specs = []shortcutSpec{{title: title, words: pos, ask: flags["ask"]}}
	} else {
		specs = discoverShortcuts(*a)
		if len(specs) > 1 && flags["yes"] == "" {
			if !isTTY(os.Stdin) {
				return errors.New("several commands to set up: run it in a terminal to pick Siri phrases, or pass -y to accept the suggestions")
			}
			if specs, err = reviewShortcuts(a.Name, specs); err != nil {
				return err
			}
		}
	}
	if len(specs) == 0 {
		fmt.Println("nothing to make")
		return nil
	}

	dir := flags["out"]
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "alm-shortcuts", sanitizeFile(a.Name))
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	alm := almPath()
	// Shortcuts runs scripts with a bare PATH (/usr/bin:/bin:…), so tools from
	// Homebrew, bun, docker… would be missing: carry this shell's PATH along.
	env := ""
	if p := os.Getenv("PATH"); p != "" {
		env = "export PATH=" + posixQuote(p) + "\n"
	}
	var files []string
	for _, sp := range specs {
		script := env + shortcutScript(alm, sp.words, sp.ask != "")
		out := filepath.Join(dir, sanitizeFile(sp.title)+".shortcut")
		if err := signShortcut(shortcutPlist(script, sp.ask, flags["silent"] == ""), out); err != nil {
			return err
		}
		files = append(files, out)
		run := "alm run " + strings.Join(sp.words, " ")
		if sp.ask != "" {
			run += " <" + strings.ToLower(sp.ask) + ">"
		}
		fmt.Printf("%s %s %s %s\n", green("+"), bold(fmt.Sprintf("%q", sp.title)), dim("→"), run)
	}
	if flags["no-open"] != "" {
		fmt.Println("  saved in", tildePath(dir), dim("(open each file to add it to Shortcuts)"))
		return nil
	}
	for _, f := range files {
		if err := exec.Command("open", f).Run(); err != nil {
			return fmt.Errorf("open %s: %w", f, err)
		}
	}
	n := "it"
	if len(files) > 1 {
		n = fmt.Sprintf("each of the %d", len(files))
	}
	fmt.Printf("\nShortcuts asks to add %s: click %s.\n", n, bold("Add Shortcut"))
	fmt.Printf("Then say \"Hey Siri, %s\". %s\n", specs[0].title, dim("First time: Shortcuts → Settings → Advanced → Allow Running Scripts."))
	return nil
}

// discoverShortcuts lists what an alias can do: the bare command, then each
// subcommand its completions declare. A subcommand with a list of values
// (`nosleep for: 30m 1h 2h`) gets a shortcut that asks for the value.
func discoverShortcuts(a Alias) []shortcutSpec {
	specs := []shortcutSpec{{title: a.Name, words: []string{a.Name}, desc: a.Description}}
	if a.Script == nil {
		return specs
	}
	words := completionWords(a.Name)
	for _, w := range words {
		if strings.HasPrefix(w[0], "-") || w[0] == "help" {
			continue
		}
		sp := shortcutSpec{title: a.Name + " " + w[0], words: []string{a.Name, w[0]}, desc: w[1]}
		for _, v := range completionWords(a.Name, w[0]) {
			if !strings.HasPrefix(v[0], "-") {
				sp.hints = append(sp.hints, v[0])
			}
		}
		if len(sp.hints) > 0 {
			sp.ask = "Which one?"
			if w[0] == "for" {
				sp.ask = "For how long?"
			}
		}
		specs = append(specs, sp)
	}
	return specs
}

// completionWords returns [word, description] pairs that complete after the
// given words, leaving out file/dir markers.
func completionWords(name string, prior ...string) [][2]string {
	out, err := almOutput(context.Background(), "", append([]string{"__complete", "script", "fish", name, ""}, prior...)...)
	if err != nil {
		return nil
	}
	var res [][2]string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if l == "" || strings.HasPrefix(l, "@") {
			continue
		}
		w, d, _ := strings.Cut(l, "\t")
		res = append(res, [2]string{w, strings.TrimSpace(d)})
	}
	return res
}

// reviewShortcuts asks, for each command, what to say to Siri (or - to skip).
func reviewShortcuts(name string, specs []shortcutSpec) ([]shortcutSpec, error) {
	in := bufio.NewReader(os.Stdin)
	ask := func(prompt string) (string, error) {
		fmt.Print(prompt)
		line, err := in.ReadString('\n')
		if err != nil && line == "" {
			return "", errors.New("cancelled")
		}
		return strings.TrimSpace(line), nil
	}
	fmt.Printf("%s can do %d things. For each, type what you'll say to Siri,\n%s for the suggestion, or %s to skip it.\n\n", bold(name), len(specs), bold("Enter"), bold("-"))
	var keep []shortcutSpec
	for _, sp := range specs {
		label := strings.Join(sp.words, " ")
		if sp.ask != "" {
			label += " …"
		}
		fmt.Printf("  %s  %s\n", cyan(label), dim(sp.desc))
		if len(sp.hints) > 0 {
			h := sp.hints
			if len(h) > 6 {
				h = append(h[:6:6], "…")
			}
			fmt.Printf("  %s\n", dim("takes a value: "+strings.Join(h, " ")))
		}
		phrase, err := ask(fmt.Sprintf("  Siri phrase [%s]: ", sp.title))
		if err != nil {
			return nil, err
		}
		if phrase == "-" {
			fmt.Println()
			continue
		}
		if phrase != "" {
			sp.title = phrase
		}
		if sp.ask != "" {
			yn, err := ask(fmt.Sprintf("  Have Siri ask %q each time? [Y/n, or type a fixed value]: ", sp.ask))
			if err != nil {
				return nil, err
			}
			switch strings.ToLower(yn) {
			case "", "y", "yes":
			case "n", "no":
				sp.ask = ""
			default:
				sp.words = append(sp.words, yn)
				sp.ask = ""
			}
		}
		keep = append(keep, sp)
		fmt.Println()
	}
	return keep, nil
}

func signShortcut(plist, out string) error {
	tmp, err := os.CreateTemp("", "alm-unsigned-*.shortcut")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(plist); err != nil {
		tmp.Close()
		return err
	}
	tmp.Close()
	os.Remove(out)
	// Shortcuts only imports signed files; "anyone" signing needs no iCloud contact.
	if b, err := exec.Command("shortcuts", "sign", "--mode", "anyone", "--input", tmp.Name(), "--output", out).CombinedOutput(); err != nil {
		return fmt.Errorf("shortcuts sign: %v %s", err, strings.TrimSpace(string(b)))
	}
	if _, err := os.Stat(out); err != nil {
		return errors.New("shortcuts sign produced no file (is Shortcuts set up on this Mac?)")
	}
	return nil
}

// almPath is how a shortcut should call alm: Shortcuts doesn't read your
// shell's PATH, so this is an absolute path, preferring a stable symlink
// (/opt/homebrew/bin/alm) over the versioned file it points to.
func almPath() string {
	for _, dir := range []string{"/opt/homebrew/bin", "/usr/local/bin", filepath.Join(os.Getenv("HOME"), ".local/bin"), filepath.Join(os.Getenv("HOME"), "go/bin")} {
		if p := filepath.Join(dir, "alm"); isFile(p) {
			return p
		}
	}
	if p, err := exec.LookPath("alm"); err == nil {
		if abs, err := filepath.Abs(p); err == nil {
			return abs
		}
	}
	if exe, err := os.Executable(); err == nil {
		return exe
	}
	return "alm"
}

// shortcutScript is the shell line the shortcut runs; with asked, the answer
// Siri collected arrives as $1.
func shortcutScript(alm string, words []string, asked bool) string {
	q := make([]string, len(words))
	for i, w := range words {
		q[i] = posixQuote(w)
	}
	line := posixQuote(alm) + " run " + strings.Join(q, " ")
	if asked {
		line += ` "$1"`
	}
	return line + " 2>&1"
}

func sanitizeFile(s string) string {
	s = strings.Map(func(r rune) rune {
		if strings.ContainsRune(`/\:*?"<>|`, r) || r < 32 {
			return '-'
		}
		return r
	}, s)
	if s == "" {
		return "alm"
	}
	return s
}

func newUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return strings.ToUpper(fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:]))
}

// shortcutPlist is an unsigned Shortcuts workflow: [Ask for Input →] Run
// Shell Script [→ Show Result, which Siri reads out].
func shortcutPlist(script, ask string, speak bool) string {
	id := newUUID()
	var actions []any
	shell := map[string]any{"Script": script, "Shell": "/bin/zsh", "UUID": id}
	if ask != "" {
		askID := newUUID()
		actions = append(actions, map[string]any{
			"WFWorkflowActionIdentifier": "is.workflow.actions.ask",
			"WFWorkflowActionParameters": map[string]any{"WFAskActionPrompt": ask, "WFInputType": "Text", "UUID": askID},
		})
		shell["Input"] = map[string]any{
			"WFSerializationType": "WFTextTokenAttachment",
			"Value":               map[string]any{"OutputUUID": askID, "Type": "ActionOutput", "OutputName": "Provided Input"},
		}
		shell["InputMode"] = "as arguments"
	}
	actions = append(actions, map[string]any{
		"WFWorkflowActionIdentifier": "is.workflow.actions.runshellscript",
		"WFWorkflowActionParameters": shell,
	})
	if speak {
		actions = append(actions, map[string]any{
			"WFWorkflowActionIdentifier": "is.workflow.actions.showresult",
			"WFWorkflowActionParameters": map[string]any{
				"Text": map[string]any{
					"WFSerializationType": "WFTextTokenString",
					"Value": map[string]any{
						"string": "\ufffc",
						"attachmentsByRange": map[string]any{
							"{0, 1}": map[string]any{"OutputUUID": id, "Type": "ActionOutput", "OutputName": "Shell Script Result"},
						},
					},
				},
			},
		})
	}
	wf := map[string]any{
		"WFWorkflowActions":                    actions,
		"WFWorkflowClientVersion":              "2607.0.2",
		"WFWorkflowMinimumClientVersion":       900,
		"WFWorkflowMinimumClientVersionString": "900",
		"WFWorkflowIcon":                       map[string]any{"WFWorkflowIconStartColor": 4282601983, "WFWorkflowIconGlyphNumber": 59511},
		"WFWorkflowImportQuestions":            []any{},
		"WFWorkflowTypes":                      []any{},
		"WFWorkflowInputContentItemClasses":    []any{},
		"WFWorkflowHasShortcutInputVariables":  false,
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString(`<plist version="1.0">`)
	writePlist(&b, wf)
	b.WriteString("</plist>\n")
	return b.String()
}

func writePlist(b *strings.Builder, v any) {
	switch v := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteString("<dict>")
		for _, k := range keys {
			b.WriteString("<key>")
			xml.EscapeText(b, []byte(k))
			b.WriteString("</key>")
			writePlist(b, v[k])
		}
		b.WriteString("</dict>")
	case []any:
		b.WriteString("<array>")
		for _, x := range v {
			writePlist(b, x)
		}
		b.WriteString("</array>")
	case string:
		b.WriteString("<string>")
		xml.EscapeText(b, []byte(v))
		b.WriteString("</string>")
	case int:
		fmt.Fprintf(b, "<integer>%d</integer>", v)
	case bool:
		if v {
			b.WriteString("<true/>")
		} else {
			b.WriteString("<false/>")
		}
	}
}
