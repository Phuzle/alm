package main

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
)

// Every subcommand reads its options here, so they all behave the same:
// --name VALUE and --name=VALUE, -abc for -a -b -c, -- to end the options,
// and an error for an option the command doesn't have.

// commonOpts go with every command that changes something.
const commonOpts = "-q,--quiet -y,--yes "

// logOpts go with every logs command.
const logOpts = "-f,--follow -n,--tail= "

// parsedArgs is a parsed command line. Options go by their long name.
type parsedArgs struct {
	opts map[string][]string
	pos  []string
}

func (p *parsedArgs) has(name string) bool { return len(p.opts[name]) > 0 }

// get is the option's last value, "" when it wasn't given.
func (p *parsedArgs) get(name string) string {
	if v := p.opts[name]; len(v) > 0 {
		return v[len(v)-1]
	}
	return ""
}

// tail is --tail of a logs command: how many lines to show.
func (p *parsedArgs) tail() (int, error) {
	if !p.has("tail") {
		return 100, nil
	}
	n, err := strconv.Atoi(p.get("tail"))
	if err != nil || n < 0 {
		return 0, fmt.Errorf("--tail takes a number of lines (got %q)", p.get("tail"))
	}
	return n, nil
}

// parseArgs reads args. spec lists the options, such as
// "-f,--force -n,--name= --release?": = takes a value, ? may have one after
// an equals sign. Of an option's names, the last is the one to ask for. With
// firstOnly, everything after the first argument is left alone.
func parseArgs(cmd, spec string, args []string, firstOnly bool) (*parsedArgs, error) {
	type opt struct {
		name string
		kind byte // 0, '=' or '?'
	}
	known := map[string]opt{}
	for _, f := range strings.Fields(spec) {
		var o opt
		if c := f[len(f)-1]; c == '=' || c == '?' {
			o.kind, f = c, f[:len(f)-1]
		}
		names := strings.Split(f, ",")
		o.name = strings.TrimLeft(names[len(names)-1], "-")
		for _, n := range names {
			known[n] = o
		}
	}
	p := &parsedArgs{opts: map[string][]string{}}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			p.pos = append(p.pos, args[i+1:]...)
			break
		}
		if len(a) < 2 || a[0] != '-' {
			p.pos = append(p.pos, a)
			if firstOnly {
				p.pos = append(p.pos, args[i+1:]...)
				break
			}
			continue
		}
		flags, val, hasVal := []string{a}, "", false
		if _, whole := known[a]; !whole {
			if k, v, ok := strings.Cut(a, "="); ok {
				flags, val, hasVal = []string{k}, v, true
			}
			if k := flags[0]; !strings.HasPrefix(k, "--") && len(k) > 2 {
				flags = nil
				for _, c := range k[1:] {
					flags = append(flags, "-"+string(c))
				}
			}
		}
		for j, f := range flags {
			o, ok := known[f]
			last := j == len(flags)-1
			switch {
			case !ok:
				return nil, fmt.Errorf("unknown option %s (see: alm %s --help)", f, cmd)
			case o.kind == 0 && hasVal && last:
				return nil, fmt.Errorf("%s takes no value", f)
			case o.kind == 0 || (o.kind == '?' && !(hasVal && last)):
				p.opts[o.name] = append(p.opts[o.name], "true")
			case hasVal && last:
				p.opts[o.name] = append(p.opts[o.name], val)
			case last && i+1 < len(args):
				i++
				p.opts[o.name] = append(p.opts[o.name], args[i])
			default:
				return nil, fmt.Errorf("%s needs a value", f)
			}
		}
	}
	return p, nil
}

// verbs are the other words for a subcommand, the same in alm serve, alm proxy
// and alm plugins.
var verbs = map[string][]string{
	"ls":      {"list", "ps"},
	"rm":      {"remove", "delete", "del", "uninstall", "unlink", "forget"},
	"logs":    {"log"},
	"update":  {"upgrade", "pull"},
	"enable":  {"on"},
	"disable": {"off"},
	"install": {"add"},
}

// verb is the subcommand that word means, out of the ones in have; word
// itself when it is none of them.
func verb(word string, have ...string) string {
	for _, h := range have {
		if h == word || slices.Contains(verbs[h], word) {
			return h
		}
	}
	return word
}

// wantsHelp looks for --help (and -h, unless hIsOption) before any --.
func wantsHelp(args []string, hIsOption bool) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == "--help" || (a == "-h" && !hIsOption) {
			return true
		}
	}
	return false
}

// quietly runs f without its normal output when quiet is set (-q). Errors
// and questions still show.
func quietly(quiet bool, f func() error) error {
	if !quiet {
		return f()
	}
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return f()
	}
	out, was := os.Stdout, sayNothing
	os.Stdout, sayNothing = null, true
	defer func() { os.Stdout, sayNothing = out, was; null.Close() }()
	return f()
}

// sayNothing silences say.
var sayNothing bool
