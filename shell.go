package main

import (
	"bufio"
	"io"
	"slices"
	"strings"
)

// posixQuote single-quotes s for sh/bash/zsh.
func posixQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// fishQuote single-quotes s for fish.
func fishQuote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "'", `\'`)
	return "'" + s + "'"
}

// psQuote single-quotes s for PowerShell (which also treats curly quotes as quotes).
func psQuote(s string) string {
	r := strings.NewReplacer("'", "''", "\u2018", "\u2018\u2018", "\u2019", "\u2019\u2019", "\u201a", "\u201a\u201a", "\u201b", "\u201b\u201b")
	return "'" + r.Replace(s) + "'"
}

// renderAliases emits shell code defining the given aliases and recording
// their names in _alm_names so they can be unset on the next reload.
func renderAliases(shell string, aliases []Alias) string {
	var b strings.Builder
	if shell == "powershell" {
		b.WriteString(psDefineHelper)
		b.WriteString("$global:__almNames = @()\n")
		for _, a := range aliases {
			// Like a POSIX alias, extra arguments are appended to the command text.
			body := a.shellCommand() + " @args"
			if a.Script != nil {
				body = "__alm_cdrun { " + body + " } @args"
			}
			b.WriteString("__alm_define " + psQuote(a.Name) + " " + psQuote(body) + "\n")
		}
		return b.String()
	}
	var names, scripts []string
	for _, a := range aliases {
		_, _, fwd := a.runTarget()
		switch {
		case shell == "fish" && fwd:
			b.WriteString("function " + fishQuote(a.Name) + "; " + a.Command + " $argv; end\n")
			b.WriteString("complete -c " + fishQuote(a.Name) + " -f -a '(__alm_script_complete)'\n")
		case shell == "fish" && a.Script != nil:
			// A plain function (no --wraps) so only our completions apply.
			b.WriteString("function " + fishQuote(a.Name) + "; alm run " + fishQuote(a.Name) + " $argv; end\n")
			b.WriteString("complete -c " + fishQuote(a.Name) + " -f -a '(__alm_script_complete)'\n")
		case shell == "fish":
			b.WriteString("alias " + fishQuote(a.Name) + " " + fishQuote(a.Command) + "\n")
		default:
			b.WriteString("alias -- " + a.Name + "=" + posixQuote(a.shellCommand()) + "\n")
		}
		names = append(names, a.Name)
		if _, _, fwd := a.runTarget(); a.Script != nil || fwd {
			scripts = append(scripts, a.Name)
		}
	}
	list := func(q func(string) string, items []string) string {
		out := make([]string, len(items))
		for i, n := range items {
			out[i] = q(n)
		}
		return strings.Join(out, " ")
	}
	switch shell {
	case "fish":
		b.WriteString("set -g _alm_names " + list(fishQuote, names) + "\n")
		b.WriteString("set -g _alm_script_names " + list(fishQuote, scripts) + "\n")
	case "zsh":
		b.WriteString("_alm_names=(" + list(posixQuote, names) + ")\n")
		b.WriteString("_alm_script_names=(" + list(posixQuote, scripts) + ")\n")
		if len(scripts) > 0 {
			// Used when complete_aliases is set; otherwise zsh expands the
			// alias to `alm run <name>` and _alm handles it.
			b.WriteString("(( $+functions[compdef] && $+functions[_alm_script_alias] )) && compdef _alm_script_alias " + list(posixQuote, scripts) + "\n")
		}
	case "bash":
		b.WriteString("_alm_names=(" + list(posixQuote, names) + ")\n")
		b.WriteString("_alm_script_names=(" + list(posixQuote, scripts) + ")\n")
		for _, n := range scripts {
			b.WriteString("complete -F _alm_script_alias -- " + posixQuote(n) + "\n")
		}
	}
	return b.String()
}

// pattern returns "name|alias1|alias2" for a command (sep "|" or " ").
func pattern(name, sep string) string {
	c := lookup(name)
	return strings.Join(append([]string{c.name}, c.aliases...), sep)
}

func mutatingWords(sep string) string {
	var out []string
	for _, c := range commands {
		if c.mutating {
			out = append(out, c.name)
			out = append(out, c.aliases...)
		}
	}
	return strings.Join(out, sep)
}

// commandWords lists alm's own commands and their short names, but not the
// ones in except. Any other word belongs to a plugin.
func commandWords(sep string, except ...string) string {
	var out []string
	for _, c := range commands {
		if !slices.Contains(except, c.name) {
			out = append(append(out, c.name), c.aliases...)
		}
	}
	return strings.Join(out, sep)
}

func expand(tpl, sep string) string {
	r := []string{"@mutating@", mutatingWords(sep), "@fixed@", commandWords(sep, "run", "serve"), "@core@", commandWords(sep, "plugins")}
	for _, c := range commands {
		r = append(r, "@"+c.name+"@", pattern(c.name, sep))
	}
	return strings.NewReplacer(r...).Replace(tpl)
}

func initScript(shell string) string {
	switch shell {
	case "zsh":
		return expand(zshInit, "|") + expand(zshCompletion, "|") + zshCompdef
	case "bash":
		return expand(bashInit, "|") + completionScript("bash")
	case "fish":
		return expand(fishInit, " ") + completionScript("fish")
	case "powershell":
		file, _ := storePath()
		return strings.Replace(psInit, "@file@", psQuote(file), 1) + completionScript("powershell")
	}
	return ""
}

func completionScript(shell string) string {
	switch shell {
	case "zsh":
		return "#compdef alm\n" + expand(zshCompletion, "|") + zshCompletionTail
	case "bash":
		return expand(bashCompletion, "|")
	case "fish":
		return expand(fishCompletion, " ")
	case "powershell":
		return expand(psCompletion, "|")
	}
	return ""
}

const zshInit = `# alm shell integration for zsh — https://github.com/phuzle/alm
typeset -ga _alm_names _alm_script_names
_alm_reload() {
  local _n
  for _n in "${_alm_names[@]}"; do unalias -- "$_n" 2>/dev/null; done
  if (( $+functions[compdef] )); then
    for _n in "${_alm_script_names[@]}"; do compdef -d "$_n" 2>/dev/null; done
  fi
  _alm_names=() _alm_script_names=()
  eval "$(command alm export zsh)"
}
alm() {
  # A script can cd this shell by writing a directory to $ALM_CD_FILE.
  local _cd= _dir _rc
  # So can serve and plugins: any command but these.
  case "$1" in (''|-*|@fixed@) ;; (*) _cd=$(command mktemp "${TMPDIR:-/tmp}/alm-cd.XXXXXX" 2>/dev/null) ;; esac
  ALM_WRAPPED=1 ALM_CD_FILE=$_cd command alm "$@"
  _rc=$?
  if [[ -n $_cd ]]; then
    _dir=$(<"$_cd"); command rm -f -- "$_cd"
    [[ -n $_dir ]] && { builtin cd -- "$_dir" || _rc=1 }
  fi
  case "$1" in
    (@mutating@) _alm_reload ;;
  esac
  return $_rc
}
`

const zshCompletion = `_alm_script_args() {
  local name=$1 line files=0 dirs=0 ret=1
  shift
  local -a cands eqcands
  for line in ${(f)"$(command alm __complete ${_alm_kind:-script} zsh "$name" "$PREFIX" "$@" 2>/dev/null)"}; do
    case $line in
      (@files) files=1 ;;
      (@dirs) dirs=1 ;;
      (*=|*=:*) eqcands+=("$line") ;;
      (*) cands+=("$line") ;;
    esac
  done
  (( ${#cands} )) && _describe -t values "$name argument" cands && ret=0
  (( ${#eqcands} )) && _describe -t options "$name option" eqcands -S '' && ret=0
  (( files )) && _files && ret=0
  (( dirs )) && _directories && ret=0
  return ret
}
_alm_script_alias() {
  _alm_script_args "${words[1]}" "${(@)words[2,CURRENT-1]}"
}
_alm() {
  local -a items
  if (( CURRENT == 2 )); then
    items=(${(f)"$(command alm __complete commands zsh 2>/dev/null)"})
    _describe -t commands 'alm command' items
    return
  fi
  local sub=${words[2]}
  shift words; (( CURRENT-- ))
  case $sub in
    (@ls@)
      _arguments -s \
        '(-a --all -d --disabled)'{-a,--all}'[show all aliases, including disabled]' \
        '(-a --all -d --disabled --inactive)'{-d,--disabled,--inactive}'[show only disabled aliases]' \
        '(-f --filter)'{-f,--filter}'[filter: name=, type=, status=, command=, note=]:filter:(name= type=alias type=script type=linked status=enabled status=disabled command= note=)' \
        '--format[format output: table, json or a Go template]:format:(table json)' \
        '--no-trunc[do not truncate long commands and notes]' \
        '(-l --long)'{-l,--long}'[long format: status and last change]' \
        '(-t --time)'{-t,--time}'[sort by last change, newest first]' \
        '(-r --reverse)'{-r,--reverse}'[reverse the order]' \
        '(-h --human)'{-h,--human}'[human-readable times (3d ago)]' \
        '-1[names only, one per line]' \
        '(-q --quiet --names)'{-q,--quiet,--names}'[print names only]' \
        '--json[print JSON]' ;;
    (@set@)
      if (( CURRENT == 2 )); then
        if [[ $PREFIX == -* ]]; then
          _arguments '-m[attach a note to the alias]:note:'
        else
          items=(${(f)"$(command alm __complete all zsh 2>/dev/null)"})
          (( ${#items} )) && _describe -t aliases 'existing alias (will be updated)' items
          _message 'new alias name'
        fi
      elif (( CURRENT > 2 )); then
        shift 2 words; (( CURRENT -= 2 ))
        [[ -n $compstate[quote] ]] && compset -q
        _normal
      fi ;;
    (@run@)
      if (( CURRENT == 2 )); then
        items=(${(f)"$(command alm __complete active zsh 2>/dev/null)"})
        _describe -t aliases 'alias' items
      else
        _alm_script_args "${words[2]}" "${(@)words[3,CURRENT-1]}"
      fi ;;
    (@script@)
      _arguments -s \
        '(-l --link)'{-l,--link}'[point at the file instead of copying it]' \
        '--shell[interpreter for scripts without a #! line]:shell:(bash sh zsh dash ksh fish)' \
        '(-e --edit)'{-e,--edit}'[write the script in your editor]' \
        '-m[attach a note]:note:' \
        '1:alias name or script file:_files' \
        '2:script file:_files' ;;
    (@edit@)
      if (( CURRENT == 2 )); then
        items=(${(f)"$(command alm __complete all zsh 2>/dev/null)"})
        _describe -t aliases 'alias' items
      fi ;;
    (@disable@)
      items=(${(f)"$(command alm __complete active zsh 2>/dev/null)"})
      _describe -t aliases 'active alias' items ;;
    (@enable@)
      items=(${(f)"$(command alm __complete disabled zsh 2>/dev/null)"})
      _describe -t aliases 'disabled alias' items ;;
    (@rm@)
      items=(${(f)"$(command alm __complete all zsh 2>/dev/null)"})
      _describe -t aliases 'alias' items ;;
    (@serve@)
      items=(${(f)"$(command alm __complete serve zsh ${words[3]} 2>/dev/null)"})
      _describe -t serve 'serve' items
      _files -/ ;;
    (@proxy@)
      items=(${(f)"$(command alm __complete proxy zsh ${words[3]} 2>/dev/null)"})
      _describe -t proxy 'proxy' items ;;
    (@show@|@rename@|@shortcuts@)
      if (( CURRENT == 2 )); then
        items=(${(f)"$(command alm __complete all zsh 2>/dev/null)"})
        _describe -t aliases 'alias' items
      fi ;;
    (init|completion)
      (( CURRENT == 2 )) && _values 'shell' zsh bash fish ;;
    (export)
      (( CURRENT == 2 )) && _values 'format' zsh bash fish json ;;
    (@install@)
      _arguments \
        '--all[every example for this OS]' \
        '1:list the examples:(ls)' \
        '--as[save one example under another name]:name' \
        '--no-setup[save only; skip the setup step]' \
        '(-f --force)'{-f,--force}'[reinstall, replace or ignore the OS check]' \
        '--ref[branch or tag to fetch]:ref' \
        '--from[examples folder or tarball URL]:source:_files' ;;
    (import)
      _arguments \
        '--disabled[import as disabled]' \
        '(-f --force)'{-f,--force}'[overwrite existing aliases]' \
        '1:alias file:_files' ;;
    (@core@) ;;
    (*) # alm plugins, and the commands plugins bring
      _alm_kind=plugin _alm_script_args "$sub" "${(@)words[2,CURRENT-1]}" ;;
  esac
}
`

// zshCompletionTail makes `alm completion zsh` work both as an autoloaded
// _alm file in $fpath and when sourced directly.
const zshCompletionTail = `if [ "$funcstack[1]" = "_alm" ]; then
  _alm "$@"
elif (( $+functions[compdef] )); then
  compdef _alm alm
fi
`

const zshCompdef = `_alm_reload
if (( $+functions[compdef] )); then
  compdef _alm alm
else
  # compinit runs after us: register completions on the first prompt.
  _alm_compdef_later() {
    (( $+functions[compdef] )) && compdef _alm alm && _alm_reload
    add-zsh-hook -d precmd _alm_compdef_later
    unfunction _alm_compdef_later
  }
  autoload -Uz add-zsh-hook && add-zsh-hook precmd _alm_compdef_later
fi
`

const bashInit = `# alm shell integration for bash — https://github.com/phuzle/alm
[ -n "${_alm_names+x}" ] || _alm_names=()
[ -n "${_alm_script_names+x}" ] || _alm_script_names=()
_alm_reload() {
  local _n
  for _n in "${_alm_names[@]}"; do unalias -- "$_n" 2>/dev/null; done
  for _n in "${_alm_script_names[@]}"; do complete -r -- "$_n" 2>/dev/null; done
  _alm_names=()
  _alm_script_names=()
  eval "$(command alm export bash)"
}
alm() {
  # A script can cd this shell by writing a directory to $ALM_CD_FILE.
  local _cd= _dir _rc
  # So can serve and plugins: any command but these.
  case "$1" in ''|-*|@fixed@) ;; *) _cd=$(command mktemp "${TMPDIR:-/tmp}/alm-cd.XXXXXX" 2>/dev/null) ;; esac
  ALM_WRAPPED=1 ALM_CD_FILE=$_cd command alm "$@"
  _rc=$?
  if [ -n "$_cd" ]; then
    _dir=$(cat -- "$_cd" 2>/dev/null); command rm -f -- "$_cd"
    if [ -n "$_dir" ]; then builtin cd -- "$_dir" || _rc=1; fi
  fi
  case "$1" in
    @mutating@) _alm_reload ;;
  esac
  return $_rc
}
_alm_reload
`

const bashCompletion = `_alm_script_words() {
  local name="$1" cur="$2" line
  shift 2
  local IFS=$'\n'
  COMPREPLY=()
  for line in $(command alm __complete "${_alm_kind:-script}" plain "$name" "$cur" "$@" 2>/dev/null); do
    case "$line" in
      @files) COMPREPLY+=( $(compgen -f -- "$cur") ) ;;
      @dirs) COMPREPLY+=( $(compgen -d -- "$cur") ) ;;
      *) [[ "$line" == "$cur"* ]] && COMPREPLY+=( "$line" ) ;;
    esac
  done
}
_alm_script_alias() {
  _alm_script_words "${COMP_WORDS[0]}" "${COMP_WORDS[COMP_CWORD]}" "${COMP_WORDS[@]:1:COMP_CWORD-1}"
}
_alm_complete() {
  local cur="${COMP_WORDS[COMP_CWORD]}" sub="${COMP_WORDS[1]}" words=""
  COMPREPLY=()
  if [ "$COMP_CWORD" -eq 1 ]; then
    words="$(command alm __complete commands 2>/dev/null)"
  else
    case "$sub" in
      @ls@) words="-a --all -d --disabled --inactive -l --long -t --time -r --reverse -h --human -1 -f --filter --format --no-trunc -q --quiet --names --json" ;;
      @set@)
        if [ "$COMP_CWORD" -eq 2 ]; then
          words="$(command alm __complete all 2>/dev/null)"
        elif [ "$COMP_CWORD" -eq 3 ]; then
          COMPREPLY=( $(compgen -c -- "$cur") ); return
        else
          COMPREPLY=( $(compgen -f -- "$cur") ); return
        fi ;;
      @run@)
        if [ "$COMP_CWORD" -eq 2 ]; then
          words="$(command alm __complete active 2>/dev/null)"
        else
          _alm_script_words "${COMP_WORDS[2]}" "$cur" "${COMP_WORDS[@]:3:COMP_CWORD-3}"; return
        fi ;;
      @script@) COMPREPLY=( $(compgen -f -W "--link --shell --edit -m" -- "$cur") ); return ;;
      @edit@) [ "$COMP_CWORD" -eq 2 ] && words="$(command alm __complete all 2>/dev/null)" ;;
      @disable@) words="$(command alm __complete active 2>/dev/null)" ;;
      @enable@) words="$(command alm __complete disabled 2>/dev/null)" ;;
      @rm@) words="$(command alm __complete all 2>/dev/null)" ;;
      @serve@) words="$(command alm __complete serve plain "${COMP_WORDS[2]}" 2>/dev/null)"
        COMPREPLY=( $(compgen -d -W "$words" -- "$cur") ); return ;;
      @proxy@) words="$(command alm __complete proxy plain "${COMP_WORDS[2]}" 2>/dev/null)" ;;
      @show@|@rename@|@shortcuts@) [ "$COMP_CWORD" -eq 2 ] && words="$(command alm __complete all 2>/dev/null)" ;;
      init|completion) [ "$COMP_CWORD" -eq 2 ] && words="zsh bash fish" ;;
      export) [ "$COMP_CWORD" -eq 2 ] && words="zsh bash fish json" ;;
      import) COMPREPLY=( $(compgen -f -W "--disabled --force" -- "$cur") ); return ;;
      @install@) words="ls --all --as --no-setup --force --ref --from" ;;
      @core@) ;;
      *) # alm plugins, and the commands plugins bring
        _alm_kind=plugin _alm_script_words "$sub" "$cur" "${COMP_WORDS[@]:2:COMP_CWORD-2}"; return ;;
    esac
  fi
  COMPREPLY=( $(compgen -W "$words" -- "$cur") )
}
complete -F _alm_complete alm
`

const fishInit = `# alm shell integration for fish — https://github.com/phuzle/alm
set -q _alm_names; or set -g _alm_names
set -q _alm_script_names; or set -g _alm_script_names
function _alm_reload
  for n in $_alm_names
    functions -e $n 2>/dev/null
  end
  for n in $_alm_script_names
    complete -e -c $n
  end
  set -g _alm_names
  set -g _alm_script_names
  command alm export fish | source
end
function alm
  set -lx ALM_WRAPPED 1
  # A script can cd this shell by writing a directory to $ALM_CD_FILE.
  set -lx ALM_CD_FILE ''
  # So can serve and plugins: any command but these.
  if not string match -qr '^(-|$)' -- "$argv[1]"; and not contains -- "$argv[1]" @fixed@
    set ALM_CD_FILE (command mktemp 2>/dev/null)
  end
  command alm $argv
  set -l rc $status
  if test -n "$ALM_CD_FILE"
    set -l dir (string collect < $ALM_CD_FILE)
    command rm -f -- $ALM_CD_FILE
    if test -n "$dir"
      builtin cd -- $dir; or set rc 1
    end
  end
  if contains -- "$argv[1]" @mutating@
    _alm_reload
  end
  return $rc
end
_alm_reload
`

const fishCompletion = `function __alm_script_complete
  set -l t (commandline -opc)
  set -l cur (commandline -ct)
  set -l name
  if test "$t[1]" = alm
    set name $t[3]
    set -e t[1..3]
  else
    set name $t[1]
    set -e t[1]
  end
  __alm_candidates script $name "$cur" $t
end
# alm plugins, and the commands plugins bring
function __alm_is_plugin
  set -l t (commandline -opc)
  test (count $t) -ge 2; and not contains -- $t[2] @core@
end
function __alm_plugin_complete
  set -l t (commandline -opc)
  set -l cur (commandline -ct)
  set -l name $t[2]
  set -e t[1..2]
  __alm_candidates plugin $name "$cur" $t
end
function __alm_candidates
  set -l cur $argv[3]
  for line in (command alm __complete $argv[1] fish $argv[2..])
    switch $line
      case @files
        __fish_complete_path "$cur"
      case @dirs
        __fish_complete_directories "$cur"
      case '*'
        echo $line
    end
  end
end
complete -c alm -f
complete -c alm -n '__fish_seen_subcommand_from @run@; and test (count (commandline -opc)) -eq 2' -a '(command alm __complete active fish)'
complete -c alm -n '__fish_seen_subcommand_from @run@; and test (count (commandline -opc)) -gt 2' -a '(__alm_script_complete)'
complete -c alm -n '__fish_seen_subcommand_from @edit@' -a '(command alm __complete all fish)'
complete -c alm -n '__fish_seen_subcommand_from @script@' -F
complete -c alm -n '__fish_seen_subcommand_from @script@' -s l -l link -d 'point at the file instead of copying it'
complete -c alm -n '__fish_seen_subcommand_from @script@' -s e -l edit -d 'write the script in your editor'
complete -c alm -n '__fish_seen_subcommand_from @script@' -l shell -x -a 'bash sh zsh dash fish' -d 'interpreter without #!'
complete -c alm -n __fish_use_subcommand -a '(command alm __complete commands fish)'
complete -c alm -n '__fish_seen_subcommand_from @ls@' -s a -l all -d 'show all aliases'
complete -c alm -n '__fish_seen_subcommand_from @ls@' -s d -l disabled -l inactive -d 'show only disabled aliases'
complete -c alm -n '__fish_seen_subcommand_from @ls@' -l names -d 'print names only'
complete -c alm -n '__fish_seen_subcommand_from @ls@' -s q -l quiet -d 'print names only'
complete -c alm -n '__fish_seen_subcommand_from @ls@' -s f -l filter -x -a 'name= type=alias type=script type=linked status=enabled status=disabled command= note=' -d 'filter aliases'
complete -c alm -n '__fish_seen_subcommand_from @ls@' -l format -x -a 'table json' -d 'table, json or a Go template'
complete -c alm -n '__fish_seen_subcommand_from @ls@' -l no-trunc -d 'do not truncate'
complete -c alm -n '__fish_seen_subcommand_from @ls@' -s l -l long -d 'long format'
complete -c alm -n '__fish_seen_subcommand_from @ls@' -s t -l time -d 'sort by last change'
complete -c alm -n '__fish_seen_subcommand_from @ls@' -s r -l reverse -d 'reverse the order'
complete -c alm -n '__fish_seen_subcommand_from @ls@' -s h -l human -d 'human-readable times'
complete -c alm -n '__fish_seen_subcommand_from @ls@' -s 1 -d 'names only'
complete -c alm -n '__fish_seen_subcommand_from @ls@' -l json -d 'print JSON'
complete -c alm -n '__fish_seen_subcommand_from @disable@' -a '(command alm __complete active fish)'
complete -c alm -n '__fish_seen_subcommand_from @enable@' -a '(command alm __complete disabled fish)'
complete -c alm -n '__fish_seen_subcommand_from @rm@ @show@ @rename@ @shortcuts@' -a '(command alm __complete all fish)'
complete -c alm -n '__fish_seen_subcommand_from @serve@' -a '(command alm __complete serve fish (commandline -opc)[3])'
complete -c alm -n '__fish_seen_subcommand_from @proxy@' -f -a '(command alm __complete proxy fish (commandline -opc)[3])'
complete -c alm -n __alm_is_plugin -a '(__alm_plugin_complete)'
complete -c alm -n '__fish_seen_subcommand_from init completion' -a 'zsh bash fish'
complete -c alm -n '__fish_seen_subcommand_from export' -a 'zsh bash fish json'
complete -c alm -n '__fish_seen_subcommand_from import' -F
complete -c alm -n '__fish_seen_subcommand_from @install@' -f -l all -d 'every example for this OS'
complete -c alm -n '__fish_seen_subcommand_from @install@' -f -a ls -d 'list the examples'
complete -c alm -n '__fish_seen_subcommand_from @install@' -f -l as -r -d 'save under another name'
complete -c alm -n '__fish_seen_subcommand_from @install@' -f -l no-setup -d 'skip the setup step'
complete -c alm -n '__fish_seen_subcommand_from @install@' -f -s f -l force -d 'reinstall or replace'
complete -c alm -n '__fish_seen_subcommand_from @install@' -f -l ref -r -d 'branch or tag to fetch'
complete -c alm -n '__fish_seen_subcommand_from @install@' -l from -r -d 'examples folder or tarball URL'
complete -c alm -n '__fish_seen_subcommand_from import' -l disabled -d 'import as disabled'
complete -c alm -n '__fish_seen_subcommand_from import' -s f -l force -d 'overwrite existing'
`

// psDefineHelper defines one alm alias as a global function. PowerShell
// resolves aliases before functions, so when a built-in alias (gc, ls, …)
// has the same name, it is repointed at an alm function and its original
// target is remembered so __alm_reload can restore it later.
const psDefineHelper = `if (-not $global:__almShadowed) { $global:__almShadowed = @{} }
# Runs a script alias; the script can cd this shell by writing a directory to $env:ALM_CD_FILE.
function global:__alm_cdrun {
  param([scriptblock]$Run)
  $f = [IO.Path]::GetTempFileName()
  $prev = $env:ALM_CD_FILE
  $env:ALM_CD_FILE = $f
  try { & $Run @args } finally {
    $env:ALM_CD_FILE = $prev
    $d = [IO.File]::ReadAllText($f).Trim()
    Remove-Item -LiteralPath $f -Force -ErrorAction SilentlyContinue
    if ($d) { Set-Location -LiteralPath $d }
  }
}
function global:__alm_define([string]$Name, [string]$Body) {
  try {
    $sb = [ScriptBlock]::Create($Body)
    Set-Item -Path "function:global:$Name" -Value $sb -ErrorAction Stop
    $existing = Get-Alias -Name $Name -ErrorAction SilentlyContinue
    if ($existing) {
      # Remember the original target once per session (never our own shim).
      if (-not $global:__almShadowed.ContainsKey($Name) -and $existing.Definition -ne "__alm_shadow_$Name") {
        $global:__almShadowed[$Name] = @{ Value = $existing.Definition; Option = $existing.Options }
      }
      Set-Item -Path "function:global:__alm_shadow_$Name" -Value $sb -ErrorAction Stop
      # Keep the alias's options: Windows PowerShell refuses to drop AllScope.
      Set-Alias -Name $Name -Value "__alm_shadow_$Name" -Option $existing.Options -Scope Global -Force -ErrorAction Stop
    }
    $global:__almNames += $Name
  } catch {
    Write-Warning "alm: cannot define '$Name' in PowerShell: $($_.Exception.Message)"
  }
}
`

// psInit hooks PreCommandLookupAction so that any change to the alias store
// (from this or another terminal) is applied before the next typed command.
const psInit = `# alm shell integration for PowerShell — https://github.com/phuzle/alm
$env:ALM_WRAPPED = '1'
$global:__almFile = @file@
$global:__almExe = (Get-Command alm -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1).Source
if (-not $global:__almNames) { $global:__almNames = @() }
function global:__alm_stamp {
  $i = Get-Item -LiteralPath $global:__almFile -ErrorAction SilentlyContinue
  if ($i) { $i.LastWriteTimeUtc.Ticks } else { 0 }
}
function global:__alm_reload {
  foreach ($n in @($global:__almNames)) {
    foreach ($f in @($n, "__alm_shadow_$n")) {
      for ($i = 0; $i -lt 3 -and (Test-Path -LiteralPath "Function:\$f"); $i++) {
        Remove-Item -LiteralPath "Function:\$f" -Force -ErrorAction SilentlyContinue
      }
    }
    if ($global:__almShadowed -and $global:__almShadowed.ContainsKey($n)) {
      $o = $global:__almShadowed[$n]
      try {
        Set-Alias -Name $n -Value $o.Value -Option $o.Option -Scope Global -Force -ErrorAction Stop
        # Windows PowerShell 5.1 doesn't reliably repoint built-in aliases in
        # every scope, so the shim also forwards to the original command.
        $t = $o.Value -replace "'", "''"
        $fwd = 'if ($MyInvocation.ExpectingInput) { $input | & ''' + $t + ''' @args } else { & ''' + $t + ''' @args }'
        Set-Item -Path "function:global:__alm_shadow_$n" -Value ([ScriptBlock]::Create($fwd))
      } catch {
        Write-Warning "alm: cannot restore alias '$n': $($_.Exception.Message)"
      }
    }
  }
  $global:__almNames = @()
  if ($global:__almExe) {
    $code = & $global:__almExe export powershell | Out-String
    if ($code) { Invoke-Expression $code }
  }
  $global:__almStamp = __alm_stamp
}
if (-not $global:__almHooked) {
  $global:__almPrevLookup = $ExecutionContext.InvokeCommand.PreCommandLookupAction
  $ExecutionContext.InvokeCommand.PreCommandLookupAction = {
    param($CommandName, $EventArgs)
    if ($EventArgs.CommandOrigin -eq 'Runspace' -and $CommandName -notlike '__alm_*') {
      if ((__alm_stamp) -ne $global:__almStamp) { __alm_reload }
    }
    if ($global:__almPrevLookup) { & $global:__almPrevLookup $CommandName $EventArgs }
  }
  $global:__almHooked = $true
}
__alm_reload
`

const psCompletion = `Register-ArgumentCompleter -Native -CommandName 'alm', 'alm.exe' -ScriptBlock {
  param($wordToComplete, $commandAst, $cursorPosition)
  $exe = $global:__almExe
  if (-not $exe) { $exe = (Get-Command alm -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1).Source }
  $els = @($commandAst.CommandElements | ForEach-Object { $_.Extent.Text })
  $idx = $els.Count
  if ($wordToComplete) { $idx = $els.Count - 1 }
  $sub = if ($els.Count -gt 1) { $els[1] } else { '' }
  $kind = $null
  $runArgs = $false
  $first = 3 # the first argument's index
  $static = @()
  if ($idx -le 1) { $kind = 'commands' }
  else {
    switch -Regex ($sub) {
      '^(@ls@)$' { $static = '-a', '--all', '-d', '--disabled', '--inactive', '-l', '--long', '-t', '--time', '-r', '--reverse', '-h', '--human', '-1', '-f', '--filter', '--format', '--no-trunc', '-q', '--quiet', '--names', '--json' }
      '^(@set@)$' { if ($idx -eq 2) { $kind = 'all' } }
      '^(@run@)$' { if ($idx -eq 2) { $kind = 'active' } else { $runArgs = $true } }
      '^(@edit@)$' { if ($idx -eq 2) { $kind = 'all' } }
      '^(@disable@)$' { $kind = 'active' }
      '^(@enable@)$' { $kind = 'disabled' }
      '^(@rm@)$' { $kind = 'all' }
      '^(@show@|@rename@|@shortcuts@)$' { if ($idx -eq 2) { $kind = 'all' } }
      '^(@serve@)$' { $kind = 'serve' }
      '^(@proxy@)$' { $kind = 'proxy' }
      '^(init|completion)$' { if ($idx -eq 2) { $static = 'zsh', 'bash', 'fish', 'powershell' } }
      '^export$' { if ($idx -eq 2) { $static = 'zsh', 'bash', 'fish', 'powershell', 'json' } }
      '^import$' { $static = '--disabled', '--force' }
      '^(@install@)$' { $static = 'ls', '--all', '--as', '--no-setup', '--force', '--ref', '--from' }
      '^(@core@)$' { }
      default { $runArgs = $true; $first = 2 } # alm plugins, and the commands plugins bring
    }
  }
  $items = @()
  if ($runArgs -and $exe) {
    $prior = @()
    if ($idx -gt $first) { $prior = @($els[$first..($idx - 1)]) }
    $of = if ($first -eq 2) { 'plugin' } else { 'script' }
    $items = @(& $exe __complete $of fish $els[$first - 1] "cur:$wordToComplete" @prior 2>$null | Where-Object { $_ -notlike '@*' } | ForEach-Object {
      $p = $_ -split [char]9, 2
      , @($p[0], $(if ($p.Count -gt 1 -and $p[1]) { $p[1] } else { $p[0] }))
    })
  } elseif ($kind -and $exe) {
    $second = @()
    if ($idx -gt 2 -and ($kind -eq 'serve' -or $kind -eq 'proxy')) { $second = @($els[2]) }
    $items = @(& $exe __complete $kind fish @second 2>$null | ForEach-Object {
      $p = $_ -split [char]9, 2
      , @($p[0], $(if ($p.Count -gt 1 -and $p[1]) { $p[1] } else { $p[0] }))
    })
  } else {
    $items = @($static | ForEach-Object { , @($_, $_) })
  }
  foreach ($it in $items) {
    if ($it[0] -like "$wordToComplete*") {
      [System.Management.Automation.CompletionResult]::new($it[0], $it[0], 'ParameterValue', $it[1])
    }
  }
}
`

// parsedAlias is one definition read by `alm import`.
type parsedAlias struct{ Name, Command string }

// parseAliasDefs reads output of `alias` (zsh/bash) or lines from an rc file:
//
//	name='value'      (zsh `alias`)
//	alias name='value' (bash `alias`, rc files)
//	alias name 'value' (fish)
func parseAliasDefs(r io.Reader) (out []parsedAlias, skipped []string) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		hadAliasKw := false
		if rest, ok := strings.CutPrefix(line, "alias "); ok {
			line = strings.TrimSpace(rest)
			hadAliasKw = true
			for strings.HasPrefix(line, "-") { // alias -- x=.., alias -g x=..
				f, rest, _ := strings.Cut(line, " ")
				_ = f
				line = strings.TrimSpace(rest)
			}
		}
		var name, raw string
		if i := strings.IndexAny(line, "= "); i > 0 && line[i] == '=' {
			name, raw = line[:i], line[i+1:]
		} else if hadAliasKw && i > 0 { // fish style: alias name 'value'
			name, raw = line[:i], strings.TrimSpace(line[i+1:])
		} else {
			skipped = append(skipped, line)
			continue
		}
		name = unquote(name)
		val, ok := unquoteValue(raw)
		if !ok || val == "" {
			skipped = append(skipped, name)
			continue
		}
		out = append(out, parsedAlias{Name: name, Command: val})
	}
	return out, skipped
}

func unquote(s string) string {
	v, ok := unquoteValue(s)
	if !ok {
		return s
	}
	return v
}

// unquoteValue performs shell-style quote removal on a single word.
// Trailing unquoted comments are dropped.
func unquoteValue(s string) (string, bool) {
	var b strings.Builder
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == '\'':
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				return "", false
			}
			b.WriteString(s[i+1 : i+1+j])
			i += j + 2
		case c == '$' && i+1 < len(s) && s[i+1] == '\'':
			i += 2
			for i < len(s) && s[i] != '\'' {
				if s[i] == '\\' && i+1 < len(s) {
					switch s[i+1] {
					case 'n':
						b.WriteByte('\n')
					case 't':
						b.WriteByte('\t')
					default:
						b.WriteByte(s[i+1])
					}
					i += 2
					continue
				}
				b.WriteByte(s[i])
				i++
			}
			if i >= len(s) {
				return "", false
			}
			i++
		case c == '"':
			i++
			for i < len(s) && s[i] != '"' {
				if s[i] == '\\' && i+1 < len(s) && strings.IndexByte("\"\\$`\n", s[i+1]) >= 0 {
					b.WriteByte(s[i+1])
					i += 2
					continue
				}
				b.WriteByte(s[i])
				i++
			}
			if i >= len(s) {
				return "", false
			}
			i++
		case c == '\\' && i+1 < len(s):
			b.WriteByte(s[i+1])
			i += 2
		case c == '#' && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t'):
			return strings.TrimSpace(b.String()), true
		default:
			b.WriteByte(c)
			i++
		}
	}
	return strings.TrimSpace(b.String()), true
}
