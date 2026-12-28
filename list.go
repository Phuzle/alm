package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"text/tabwriter"
	"text/template"
	"time"
	"unicode/utf8"
)

// Every ls is a listSpec printed by runList, so they all take the same
// options: only what's active unless -a, -d for the rest, -f to filter,
// --format, --json, -q for names.

const listOptions = "-a,--all -d,--disabled,--inactive -f,--filter= --format= --json -q,-1,--names,--quiet --no-trunc -l,--long -t,--time -r,--reverse -h,--human "

const listHelp = `  -a, --all               everything, also what isn't active
  -d, --inactive          only what isn't active
  -f, --filter KEY=VALUE  only what matches (repeat; a word alone matches the name)
      --format FORMAT     table, json or a Go template, like '{{.Name}}'
      --json              one JSON array
  -q, --quiet             names only (also -1)
      --no-trunc          don't shorten long values
  -l, --long              more columns
  -t                      newest first
  -r                      reverse the order
  -h                      times as "3d ago"`

type listShow int

const (
	colBase   listShow = iota
	colStatus          // with -a, -d or -l
	colLong            // with -l
	colHidden          // only in --format, --json and filters
)

type listCol struct {
	name   string // {{.Name}} in --format, name= in --filter
	head   string
	show   listShow
	max    int      // shorten to this
	left   bool     // from the left, for paths
	dim    bool     //
	drop   bool     // leave the column out when it's empty
	values []string // the only values a filter takes
}

type listItem struct {
	vals   map[string]string
	times  map[string]time.Time // columns that hold a time
	active bool
	when   time.Time // for -t
	json   any       // what --json prints
	sub    []listItem
	path   string // a column that holds a path here, shortened from the left
}

type listSpec struct {
	cmd    string // serve ls
	active string // what a plain ls shows: running servers
	off    string // the rest: stopped
	empty  string // when there is nothing at all
	cols   []listCol
	table  []string            // the column order in the table, when it differs
	keys   map[string]string   // other names for filters
	also   map[string][]string // values a filter value covers too: script → linked
	flags  map[string]string   // more options, each an exact filter: --group → group
}

type listOpts struct {
	all, off, long, byTime, reverse, human, quiet, trunc, json bool
	format                                                     string
	filter                                                     map[string][]string
	exact                                                      map[string]string
}

func (s *listSpec) col(key string) *listCol {
	key = strings.ToLower(key)
	if k := s.keys[key]; k != "" {
		key = k
	}
	i := slices.IndexFunc(s.cols, func(c listCol) bool { return strings.ToLower(c.name) == key })
	if i < 0 {
		return nil
	}
	return &s.cols[i]
}

func (s *listSpec) filterKeys() (keys []string) {
	for _, c := range s.cols {
		k := strings.ToLower(c.name)
		if len(c.values) > 0 {
			k += "=" + strings.Join(c.values, "|")
		}
		keys = append(keys, k)
	}
	return keys
}

func (s *listSpec) help() string {
	fields := make([]string, len(s.cols))
	for i, c := range s.cols {
		fields[i] = "." + c.name
	}
	more := ""
	for f, k := range s.flags {
		more += fmt.Sprintf("\n      --%-18s only this %s", f+" NAME", k)
	}
	return "usage: alm " + s.cmd + " [options]\n\nLists " + s.active + ".\n\n" + listHelp + more +
		"\n\nFilters: " + strings.Join(s.filterKeys(), ", ") + "\nFields for --format: " + strings.Join(fields, " ")
}

// options is every option of this ls, for parseArgs.
func (s *listSpec) options() string {
	spec := listOptions
	for f := range s.flags {
		spec += "--" + f + "= "
	}
	return spec
}

// asked tells whether args ask for this list: ls, nothing at all, or only
// options of ls. rest is what goes to parse.
func (s *listSpec) asked(args []string) (rest []string, ok bool) {
	if len(args) == 0 {
		return nil, true
	}
	if verb(args[0], "ls") == "ls" {
		return args[1:], true
	}
	if !strings.HasPrefix(args[0], "-") || wantsHelp(args, false) {
		return nil, false
	}
	p, err := parseArgs(s.cmd, s.options(), args, false)
	if err != nil || len(p.pos) > 1 || (len(p.pos) == 1 && verb(p.pos[0], "ls") != "ls") {
		return nil, false
	}
	if len(p.pos) == 1 {
		i := slices.Index(args, p.pos[0])
		args = slices.Delete(slices.Clone(args), i, i+1)
	}
	return args, true
}

// parse reads the options of an ls. It returns nil after printing the help.
func (s *listSpec) parse(args []string) (*listOpts, error) {
	if wantsHelp(args, true) {
		fmt.Println(s.help())
		return nil, nil
	}
	p, err := parseArgs(s.cmd, s.options(), args, false)
	if err != nil {
		return nil, err
	}
	if len(p.pos) > 0 {
		return nil, fmt.Errorf("%s takes no arguments (got %q); to search, use --filter name=%s", s.cmd, p.pos[0], p.pos[0])
	}
	return s.read(p)
}

// read turns parsed options into what to list.
func (s *listSpec) read(p *parsedArgs) (o *listOpts, err error) {
	o = &listOpts{all: p.has("all"), off: p.has("inactive"), long: p.has("long"), byTime: p.has("time"), reverse: p.has("reverse"),
		human: p.has("human"), quiet: p.has("quiet"), trunc: !p.has("no-trunc"), json: p.has("json"), format: p.get("format"), exact: map[string]string{}}
	for f, k := range s.flags {
		if v := p.get(f); v != "" {
			o.exact[k] = v
		} else if p.has(f) {
			return nil, fmt.Errorf("--%s needs a value", f)
		}
	}
	if o.filter, err = s.parseFilter(p.opts["filter"]); err != nil {
		return nil, err
	}
	// A status filter picks active or not itself, so it implies -a.
	o.all = o.all || len(o.filter["Status"]) > 0
	// A plugin gets everything from --json, as before ls showed only what's
	// active: one written for an older alm counts on it.
	o.all = o.all || (o.json && !o.off && os.Getenv("ALM_PLUGIN_NAME") != "")
	return o, nil
}

// parseFilter reads key=value terms. Values for the same key are
// alternatives (OR); different keys must all match (AND), like docker.
func (s *listSpec) parseFilter(terms []string) (map[string][]string, error) {
	f := map[string][]string{}
	for _, t := range terms {
		k, v, ok := strings.Cut(t, "=")
		if !ok { // a bare word filters by name
			k, v = "name", t
		}
		c, v := s.col(strings.TrimSpace(k)), strings.TrimSpace(v)
		if c == nil {
			return nil, fmt.Errorf("unknown filter %q (use %s)", k, strings.Join(s.filterKeys(), ", "))
		}
		if len(c.values) > 0 && !slices.Contains(c.values, v) {
			return nil, fmt.Errorf("the %s filter takes %s (got %q)", strings.ToLower(c.name), strings.Join(c.values, ", "), v)
		}
		f[c.name] = append(f[c.name], v)
	}
	return f, nil
}

// matches reports whether the item itself passes the filter.
func (s *listSpec) matches(it listItem, filter map[string][]string, exact map[string]string) bool {
	for k, v := range exact {
		if it.vals[s.col(k).name] != v {
			return false
		}
	}
	for name, want := range filter {
		have, fixed := it.vals[name], len(s.col(name).values) > 0
		if !slices.ContainsFunc(want, func(v string) bool {
			if fixed {
				return v == have || slices.Contains(s.also[v], have)
			}
			return textMatch(v, have)
		}) {
			return false
		}
	}
	return true
}

// textMatch: a glob when the pattern has * ? or [, otherwise a substring.
// Case-insensitive.
func textMatch(pattern, s string) bool {
	pattern, s = strings.ToLower(pattern), strings.ToLower(s)
	if strings.ContainsAny(pattern, "*?[") {
		ok, err := path.Match(pattern, s)
		return err == nil && ok
	}
	return strings.Contains(s, pattern)
}

// runList prints the items that o asks for.
func runList(s *listSpec, o *listOpts, items []listItem) error {
	total, hidden := len(items), 0
	var kept []listItem
	for _, it := range items {
		// An item stands for its sub items too: a link with one matching rule stays.
		own := append([]listItem{it}, it.sub...)
		if !slices.ContainsFunc(own, func(x listItem) bool { return s.matches(x, o.filter, o.exact) }) {
			continue
		}
		on := slices.ContainsFunc(own, func(x listItem) bool { return x.active })
		off := slices.ContainsFunc(own, func(x listItem) bool { return !x.active })
		switch {
		case o.off && !off:
		case !o.off && !o.all && !on:
			hidden++
		default:
			kept = append(kept, it)
		}
	}
	if o.byTime {
		slices.SortStableFunc(kept, func(a, b listItem) int { return b.when.Compare(a.when) })
	}
	if o.reverse {
		slices.Reverse(kept)
	}
	switch {
	case o.format != "" && o.format != "table":
		return s.printFormat(kept, o)
	case o.json:
		return printJSONList(kept)
	case o.quiet:
		for _, it := range kept {
			fmt.Println(it.vals["Name"])
		}
		return nil
	}
	note := func(m string) { fmt.Fprintln(os.Stderr, dim(m)) }
	switch {
	case len(kept) > 0:
		s.printTable(kept, o)
		if hidden > 0 {
			note(fmt.Sprintf("+%d %s (alm %s -a)", hidden, s.off, s.cmd))
		}
	case total == 0:
		note(s.empty)
	case hidden > 0:
		note(fmt.Sprintf("nothing to show (%d %s; use `alm %s -a`)", hidden, s.off, s.cmd))
	case len(o.filter)+len(o.exact) > 0:
		note("nothing matches the filter")
	default:
		note(fmt.Sprintf("nothing to show (%d saved; use `alm %s -a`)", total, s.cmd))
	}
	return nil
}

func printJSONList(items []listItem) error {
	rows := make([]any, len(items))
	for i, it := range items {
		rows[i] = it.json
	}
	return printJSON(rows)
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// cell is the text of a column, with times as -h asks.
func (it listItem) cell(name string, human bool) string {
	if t, ok := it.times[name]; ok {
		return formatTime(t, human)
	}
	return it.vals[name]
}

func (s *listSpec) printTable(items []listItem, o *listOpts) {
	order := s.table
	if order == nil {
		for _, c := range s.cols {
			order = append(order, c.name)
		}
	}
	type line struct {
		cells  []string
		active bool
	}
	var cols []*listCol
	var lines []line
	for _, it := range items {
		lines = append(lines, line{active: it.active})
		for _, x := range it.sub {
			lines = append(lines, line{active: x.active})
		}
	}
	for _, name := range order {
		c := s.col(name)
		if c.show == colHidden || (c.show == colLong && !o.long) || (c.show == colStatus && !(o.all || o.off || o.long)) {
			continue
		}
		var cells []string
		empty := true
		add := func(it listItem, prefix string) {
			v := strings.ReplaceAll(it.cell(name, o.human), "\n", " ⏎ ")
			empty = empty && (v == "" || v == "-")
			if o.trunc && (c.left || name == it.path) {
				v = truncateLeft(v, c.max)
			} else if o.trunc {
				v = truncate(v, c.max)
			}
			if len(cols) == 0 {
				v = prefix + v
			}
			cells = append(cells, v)
		}
		for _, it := range items {
			add(it, "")
			for _, x := range it.sub {
				add(x, "  ↳ ")
			}
		}
		if c.drop && empty {
			continue
		}
		cols = append(cols, c)
		for i := range lines {
			lines[i].cells = append(lines[i].cells, cells[i])
		}
	}

	widths := make([]int, len(cols))
	for i, c := range cols {
		widths[i] = utf8.RuneCountInString(c.head)
		for _, l := range lines {
			if l.cells[i] == "" && i < len(cols)-1 {
				l.cells[i] = "-"
			}
			widths[i] = max(widths[i], utf8.RuneCountInString(l.cells[i]))
		}
	}
	print := func(text func(i int) string, paint func(i int, s string) string) {
		var b strings.Builder
		for i := range cols {
			v := text(i)
			b.WriteString(paint(i, v))
			if i < len(cols)-1 {
				b.WriteString(strings.Repeat(" ", widths[i]-utf8.RuneCountInString(v)+3))
			}
		}
		fmt.Println(strings.TrimRight(b.String(), " "))
	}
	print(func(i int) string { return cols[i].head }, func(_ int, v string) string { return bold(v) })
	for _, l := range lines {
		print(func(i int) string { return l.cells[i] }, func(i int, v string) string {
			switch {
			case cols[i].name == "Status":
				return paintStatus(v)
			case !l.active || cols[i].dim:
				return dim(v)
			case i == 0:
				return cyan(v)
			}
			return v
		})
	}
}

func paintStatus(s string) string {
	switch s {
	case "enabled", "running", "up", "on", "installed":
		return green(s)
	case "starting", "down", "update", "name taken":
		return yellow(s)
	case "gone", "broken":
		return red(s)
	}
	return dim(s)
}

// printFormat is docker's --format:
//
//	json                        one JSON object per line
//	table {{.Name}}\t{{.Type}}  header row + aligned columns
//	{{.Name}}: {{.Command}}     a Go template per item
func (s *listSpec) printFormat(items []listItem, o *listOpts) error {
	var rows []map[string]string
	add := func(it listItem) {
		r := map[string]string{}
		for _, c := range s.cols {
			r[c.name] = it.cell(c.name, o.human)
		}
		rows = append(rows, r)
	}
	for _, it := range items {
		add(it)
		for _, x := range it.sub {
			add(x)
		}
	}
	if o.format == "json" {
		for _, r := range rows {
			var b bytes.Buffer // in the order of the columns
			for i, c := range s.cols {
				b.WriteString(map[bool]string{true: "{", false: ","}[i == 0] + jsonText(c.name) + ":" + jsonText(r[c.name]))
			}
			fmt.Println(b.String() + "}")
		}
		return nil
	}
	format := strings.NewReplacer(`\t`, "\t", `\n`, "\n").Replace(o.format)
	table := false
	if rest, ok := strings.CutPrefix(format, "table"); ok && (rest[0] == ' ' || rest[0] == '\t') {
		table, format = true, strings.TrimLeft(rest, " ")
	}
	fail := func(err error) error {
		if strings.Contains(err.Error(), "map has no entry") {
			var fields []string
			for _, c := range s.cols {
				fields = append(fields, "."+c.name)
			}
			return fmt.Errorf("--format: %v (fields: %s)", err, strings.Join(fields, " "))
		}
		return fmt.Errorf("--format: %v", err)
	}
	tmpl, err := template.New("format").Option("missingkey=error").Funcs(template.FuncMap{
		"upper": strings.ToUpper, "lower": strings.ToLower, "trunc": func(n int, s string) string { return truncate(s, n) },
		"json": func(v any) string { b, _ := json.Marshal(v); return string(b) },
	}).Parse(format)
	if err != nil {
		return fail(err)
	}
	heads := map[string]string{}
	for _, c := range s.cols {
		heads[c.name] = c.head
	}
	// A wrong field is an error even when there is nothing to list.
	if err := tmpl.Execute(io.Discard, heads); err != nil {
		return fail(err)
	}
	var out io.Writer = os.Stdout
	if table {
		tw := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
		defer tw.Flush()
		out, rows = tw, append([]map[string]string{heads}, rows...)
	}
	for _, r := range rows {
		if err := tmpl.Execute(out, r); err != nil {
			return fail(err)
		}
		fmt.Fprintln(out)
	}
	return nil
}

func jsonText(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSpace(b.String())
}

// complete offers the options of this ls.
func (s *listSpec) complete(emit func(name, desc string)) {
	for _, c := range [][2]string{{"--all", "Everything, not only " + s.active}, {"--inactive", "Only the rest: " + s.off}, {"--filter", "KEY=VALUE, such as name=web"},
		{"--format", "table, json or a Go template"}, {"--json", "One JSON array"}, {"--quiet", "Names only"}, {"--long", "More columns"},
		{"--no-trunc", "Don't shorten long values"}, {"--time", "Newest first"}, {"--reverse", "Reverse the order"}, {"--human", "Times like 3d ago"}} {
		emit(c[0], c[1])
	}
	for f, k := range s.flags {
		emit("--"+f, "Only this "+k)
	}
}
