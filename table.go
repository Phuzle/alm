package main

import (
	"fmt"
	"time"
	"unicode/utf8"
)

// Column limits for `alm ls`, like docker's truncated columns. --no-trunc lifts them.
const (
	maxCommandWidth = 60
	maxNoteWidth    = 48
)

// aliasType is the TYPE column: alias, script or linked (a script alm points at).
func aliasType(a Alias) string {
	switch {
	case a.Script == nil:
		return "alias"
	case a.Script.Linked:
		return "linked"
	default:
		return "script"
	}
}

func truncate(s string, n int) string {
	if n <= 0 || utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

// truncateLeft keeps the end of s (for paths, where the file name matters most).
func truncateLeft(s string, n int) string {
	if n <= 0 || utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return "…" + string(r[len(r)-n+1:])
}

// formatTime renders an alias timestamp for the UPDATED column.
func formatTime(t time.Time, human bool) string {
	if t.IsZero() {
		return "-"
	}
	if !human {
		return t.Local().Format("2006-01-02 15:04")
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d < 30*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	case d < 365*24*time.Hour:
		return fmt.Sprintf("%dmo ago", int(d.Hours()/24/30))
	}
	return fmt.Sprintf("%dy ago", int(d.Hours()/24/365))
}

var aliasList = &listSpec{
	cmd: "ls", active: "your enabled aliases", off: "disabled", empty: "no aliases yet — try: alm set ll 'ls -la'",
	cols: []listCol{
		{name: "Name", head: "ALIAS"},
		{name: "Type", head: "TYPE", values: []string{"alias", "script", "linked"}},
		{name: "Status", head: "STATUS", show: colStatus, values: []string{"enabled", "disabled"}},
		{name: "Command", head: "COMMAND", max: maxCommandWidth},
		{name: "Note", head: "NOTE", max: maxNoteWidth, dim: true, drop: true},
		{name: "Path", head: "PATH", show: colHidden},
		{name: "Created", head: "CREATED", show: colHidden},
		{name: "Updated", head: "UPDATED", show: colLong},
	},
	table: []string{"Name", "Type", "Status", "Updated", "Command", "Note"},
	keys:  map[string]string{"comment": "note", "description": "note"},
	also:  map[string][]string{"script": {"linked"}},
}

func aliasItem(a Alias) listItem {
	it := listItem{active: a.Enabled, when: a.UpdatedAt, json: a,
		times: map[string]time.Time{"Created": a.CreatedAt, "Updated": a.UpdatedAt},
		vals:  map[string]string{"Name": a.Name, "Type": aliasType(a), "Status": "enabled", "Command": a.Command, "Note": a.Description}}
	if !a.Enabled {
		it.vals["Status"] = "disabled"
	}
	if a.Script != nil {
		it.vals["Path"] = a.scriptFile()
		it.vals["Command"] = tildePath(a.scriptFile())
		it.path = "Command"
	}
	return it
}

func cmdList(args []string) error {
	o, err := aliasList.parse(args)
	if o == nil {
		return err
	}
	s, err := loadStore()
	if err != nil {
		return err
	}
	var items []listItem
	for _, a := range s.Filter(nil) {
		items = append(items, aliasItem(a))
	}
	return runList(aliasList, o, items)
}
