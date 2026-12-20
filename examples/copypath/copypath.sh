#!/usr/bin/env bash
# copypath — copy the path of files and folders, from Finder or the command line
#
#   copypath [PATH...]       copy the paths given, or Finder's selection, or the
#                            folder open in Finder when nothing is selected
#     --full                 /Users/you/… instead of ~/…
#     --raw                  don't shell-quote paths with spaces or quotes
#     --cd                   copy "cd FOLDER" (a file's own folder)
#     --line                 several paths on one line instead of one per line
#     --json                 copy a JSON array of full paths
#     --print                print only, don't touch the clipboard
#
#   copypath install         add "Copy Path" to Finder's right-click menu (Quick
#                            Actions) and ⌃⌥⌘C for the selection or open folder
#     --key=KEYS             another shortcut: ^ ctrl, ~ option, @ cmd, $ shift,
#                            then a letter (default ^~@c), or --key=none
#   copypath uninstall       remove them
#   copypath toolbar         make a Finder toolbar button that copies the open
#                            folder's path (⌘-drag it into the toolbar)
#   copypath status          what's installed
#
# Paths with spaces or quotes are quoted so they paste into a shell as-is:
# ~/Downloads/'my data.csv'. Finder needs permission to be asked for its selection;
# macOS asks once.
#
# alm:os: darwin
# alm:setup: install
# alm:complete: install[Add the Finder Quick Action and shortcut] uninstall[Remove them] toolbar[Make a Finder toolbar button] status[What's installed] --full[Full path, not ~] --raw[No shell quoting] --cd[Copy cd FOLDER] --line[All on one line] --json[JSON array] --print[Print only] --help @files
# alm:complete install: --key=^~@c --key=none
set -euo pipefail

usage() { awk 'NR > 1 { if (/^# alm:/) exit; sub(/^# ?/, ""); print }' "$0"; }
die() { echo "copypath: $*" >&2; exit 1; }

SELF=$(cd "$(dirname "$0")" && pwd)/$(basename "$0")
SERVICES=$HOME/Library/Services
MENU_ITEM="Copy Path"                 # right-click → Quick Actions, for selected items
KEY_ITEM="Copy Path of Selection"     # the shortcut: selection, or the open folder
TOOLBAR_APP=$HOME/Applications/Copy\ Path.app

# ---------------------------------------------------------------- formatting --

# quote PATH: as-is when it is shell-safe, otherwise in single quotes.
quote() {
  local s=$1
  if [[ $s =~ ^[A-Za-z0-9_./+@%,:=-]*$ ]]; then
    printf '%s' "$s"
  else
    local q="'\\''"
    printf "'%s'" "${s//\'/$q}"
  fi
}

# show PATH: the form to copy, per --full and --raw.
show() {
  local p=$1 rest
  if ! $full && [[ $p == "$HOME" || $p == "$HOME"/* ]]; then
    rest=${p#"$HOME"}
    rest=${rest#/}
    if [ -z "$rest" ]; then printf '~'; return; fi
    if $raw; then printf '~/%s' "$rest"; else printf '~/'; quote "$rest"; fi
    return
  fi
  if $raw; then printf '%s' "$p"; else quote "$p"; fi
}

json_string() {
  local s=$1
  s=${s//\\/\\\\}; s=${s//\"/\\\"}; s=${s//$'\t'/\\t}; s=${s//$'\n'/\\n}
  printf '"%s"' "$s"
}

# absolute PATH, with . and .. resolved but symlinks kept, without a trailing slash.
absolute() {
  local p=$1 dir base
  [ -e "$p" ] || [ -L "$p" ] || die "no such file or folder: $p"
  if [ -d "$p" ] && ! [ -L "$p" ]; then
    (cd -L -- "$p" && pwd -L)
    return
  fi
  dir=$(dirname -- "$p"); base=$(basename -- "$p")
  dir=$(cd -L -- "$dir" && pwd -L)
  [ "$dir" = / ] && dir=""
  printf '%s/%s' "$dir" "$base"
}

# Finder's selection, or the folder in its front window, or the Desktop.
finder_paths() {
  osascript <<'AS'
tell application "Finder"
  set picked to selection as alias list
  if picked is {} then
    if (count of Finder windows) > 0 then
      set picked to {(target of front Finder window) as alias}
    else
      set picked to {desktop as alias}
    end if
  end if
  set out to ""
  repeat with f in picked
    set out to out & POSIX path of f & linefeed
  end repeat
  return out
end tell
AS
}

copy_paths() {
  local paths=() p
  if [ $# -gt 0 ]; then
    for p in "$@"; do paths+=("$(absolute "$p")"); done
  else
    [ "$(uname)" = Darwin ] || die "give paths (Finder is macOS only)"
    while IFS= read -r p; do
      [ -n "$p" ] || continue
      [ "$p" = / ] || p=${p%/}
      paths+=("$p")
    done < <(finder_paths) || die "couldn't ask Finder for its selection"
    [ ${#paths[@]} -gt 0 ] || die "nothing selected in Finder"
  fi

  local out="" sep=$'\n'
  $line && sep=" "
  if $json; then
    out="["
    for p in "${paths[@]}"; do out+="$(json_string "$p"),"; done
    out="${out%,}]"
  elif $cd; then
    p=${paths[0]}
    [ -d "$p" ] || p=$(dirname "$p")
    out="cd $(show "$p")"
  else
    for p in "${paths[@]}"; do out+="$(show "$p")$sep"; done
    out=${out%"$sep"}
  fi

  printf '%s\n' "$out"
  $print && return 0
  if command -v pbcopy >/dev/null; then printf '%s' "$out" | pbcopy
  elif command -v wl-copy >/dev/null; then printf '%s' "$out" | wl-copy
  elif command -v xclip >/dev/null; then printf '%s' "$out" | xclip -selection clipboard
  else die "no clipboard tool found (pbcopy, wl-copy or xclip); use --print"
  fi
  # A notification when there's no terminal to see the output (Finder, shortcut).
  if ! [ -t 1 ] && command -v osascript >/dev/null; then
    local note=$out
    [ ${#paths[@]} -gt 1 ] && ! $json && ! $cd && note="${#paths[@]} paths"
    NOTE=$note osascript -e 'display notification (system attribute "NOTE") with title "Copied"' >/dev/null 2>&1 || true
  fi
}

# ----------------------------------------------------------------- install --

xml_escape() { local s=$1; s=${s//&/&amp;}; s=${s//</&lt;}; s=${s//>/&gt;}; printf '%s' "$s"; }

# write_workflow NAME INPUT COMMAND: an Automator Quick Action for Finder.
# INPUT is "files" (needs selected items) or "none" (always available).
write_workflow() {
  local name=$1 input=$2 cmd dir send="" in_type
  cmd=$(xml_escape "$3")
  dir="$SERVICES/$name.workflow/Contents"
  mkdir -p "$dir"
  if [ "$input" = files ]; then
    in_type=com.apple.Automator.fileSystemObject
    send='<key>NSSendFileTypes</key><array><string>public.item</string></array>'
  else
    in_type=com.apple.Automator.nothing
  fi
  cat >"$dir/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>NSServices</key>
	<array>
		<dict>
			<key>NSIconName</key><string>NSActionTemplate</string>
			<key>NSMenuItem</key><dict><key>default</key><string>$name</string></dict>
			<key>NSMessage</key><string>runWorkflowAsService</string>
			<key>NSRequiredContext</key><dict><key>NSApplicationIdentifier</key><string>com.apple.finder</string></dict>
			$send
		</dict>
	</array>
</dict>
</plist>
PLIST
  cat >"$dir/document.wflow" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>AMApplicationBuild</key><string>534</string>
	<key>AMApplicationVersion</key><string>2.10</string>
	<key>AMDocumentVersion</key><string>2</string>
	<key>actions</key>
	<array>
		<dict>
			<key>action</key>
			<dict>
				<key>AMAccepts</key>
				<dict>
					<key>Container</key><string>List</string>
					<key>Optional</key><true/>
					<key>Types</key><array><string>com.apple.cocoa.string</string></array>
				</dict>
				<key>AMActionVersion</key><string>2.0.3</string>
				<key>AMApplication</key><array><string>Automator</string></array>
				<key>AMParameterProperties</key>
				<dict>
					<key>COMMAND_STRING</key><dict/>
					<key>CheckedForUserDefaultShell</key><dict/>
					<key>inputMethod</key><dict/>
					<key>shell</key><dict/>
					<key>source</key><dict/>
				</dict>
				<key>AMProvides</key>
				<dict>
					<key>Container</key><string>List</string>
					<key>Types</key><array><string>com.apple.cocoa.string</string></array>
				</dict>
				<key>ActionBundlePath</key><string>/System/Library/Automator/Run Shell Script.action</string>
				<key>ActionName</key><string>Run Shell Script</string>
				<key>ActionParameters</key>
				<dict>
					<key>COMMAND_STRING</key><string>$cmd</string>
					<key>CheckedForUserDefaultShell</key><true/>
					<key>inputMethod</key><integer>1</integer>
					<key>shell</key><string>/bin/bash</string>
					<key>source</key><string></string>
				</dict>
				<key>BundleIdentifier</key><string>com.apple.RunShellScript</string>
				<key>CFBundleVersion</key><string>2.0.3</string>
				<key>CanShowSelectedItemsWhenRun</key><false/>
				<key>CanShowWhenRun</key><true/>
				<key>Category</key><array><string>AMCategoryUtilities</string></array>
				<key>Class Name</key><string>RunShellScriptAction</string>
				<key>InputUUID</key><string>$(uuidgen)</string>
				<key>Keywords</key><array><string>Shell</string><string>Script</string></array>
				<key>OutputUUID</key><string>$(uuidgen)</string>
				<key>UUID</key><string>$(uuidgen)</string>
				<key>UnlocalizedApplications</key><array><string>Automator</string></array>
				<key>arguments</key>
				<dict>
					<key>0</key><dict><key>default value</key><integer>0</integer><key>name</key><string>inputMethod</string><key>required</key><string>0</string><key>type</key><string>0</string><key>uuid</key><string>0</string></dict>
					<key>1</key><dict><key>default value</key><false/><key>name</key><string>CheckedForUserDefaultShell</string><key>required</key><string>0</string><key>type</key><string>0</string><key>uuid</key><string>1</string></dict>
					<key>2</key><dict><key>default value</key><string></string><key>name</key><string>source</string><key>required</key><string>0</string><key>type</key><string>0</string><key>uuid</key><string>2</string></dict>
					<key>3</key><dict><key>default value</key><string></string><key>name</key><string>COMMAND_STRING</string><key>required</key><string>0</string><key>type</key><string>0</string><key>uuid</key><string>3</string></dict>
					<key>4</key><dict><key>default value</key><string>/bin/sh</string><key>name</key><string>shell</string><key>required</key><string>0</string><key>type</key><string>0</string><key>uuid</key><string>4</string></dict>
				</dict>
				<key>conversionLabel</key><integer>0</integer>
				<key>isViewVisible</key><integer>1</integer>
				<key>location</key><string>309.000000:305.000000</string>
				<key>nibPath</key><string>/System/Library/Automator/Run Shell Script.action/Contents/Resources/Base.lproj/main.nib</string>
			</dict>
			<key>isViewVisible</key><integer>1</integer>
		</dict>
	</array>
	<key>connectors</key><dict/>
	<key>workflowMetaData</key>
	<dict>
		<key>applicationBundleID</key><string>com.apple.finder</string>
		<key>applicationBundleIDsByPath</key><dict><key>/System/Library/CoreServices/Finder.app</key><string>com.apple.finder</string></dict>
		<key>applicationPath</key><string>/System/Library/CoreServices/Finder.app</string>
		<key>applicationPaths</key><array><string>/System/Library/CoreServices/Finder.app</string></array>
		<key>inputTypeIdentifier</key><string>$in_type</string>
		<key>outputTypeIdentifier</key><string>com.apple.Automator.nothing</string>
		<key>presentationMode</key><integer>15</integer>
		<key>processesInput</key><false/>
		<key>serviceApplicationBundleID</key><string>com.apple.finder</string>
		<key>serviceApplicationPath</key><string>/System/Library/CoreServices/Finder.app</string>
		<key>serviceInputTypeIdentifier</key><string>$in_type</string>
		<key>serviceOutputTypeIdentifier</key><string>com.apple.Automator.nothing</string>
		<key>serviceProcessesInput</key><false/>
		<key>systemImageName</key><string>NSActionTemplate</string>
		<key>useAutomaticInputType</key><false/>
		<key>workflowTypeIdentifier</key><string>com.apple.Automator.servicesMenu</string>
	</dict>
</dict>
</plist>
PLIST
  plutil -lint -s "$dir/Info.plist" "$dir/document.wflow" || die "wrote a broken workflow in $dir"
}

# A copy of this script the Quick Actions run, so they keep working if the
# original moves (alm keeps scripts in its own folder; this is a stable path).
installed_copy() {
  local home=${ALM_SCRIPT_HOME:-$HOME/.config/copypath}
  mkdir -p "$home"
  [ "$SELF" = "$home/copypath.sh" ] || cp "$SELF" "$home/copypath.sh"
  chmod +x "$home/copypath.sh"
  printf '%s' "$home/copypath.sh"
}

# Edit one entry of the Services settings (domain pbs), leaving the rest alone.
pbs_edit() { # plutil ARGS… on the exported settings
  local f; f=$(mktemp)
  defaults export pbs "$f" 2>/dev/null || plutil -create xml1 "$f"
  plutil -insert NSServicesStatus -dictionary "$f" 2>/dev/null || true
  if plutil "$@" "$f" 2>/dev/null; then defaults import pbs "$f"; fi
  rm -f "$f"
}

set_key() { # NAME KEYS|none
  local id="NSServicesStatus.(null) - $1 - runWorkflowAsService"
  if [ "$2" = none ]; then
    pbs_edit -remove "$id"
    return
  fi
  local k=${2//\\/\\\\}
  pbs_edit -replace "$id" -json "{\"enabled_context_menu\":true,\"enabled_services_menu\":true,\"key_equivalent\":\"$k\",\"presentation_modes\":{\"ContextMenu\":true,\"ServicesMenu\":true}}"
}

refresh_services() {
  /System/Library/CoreServices/pbs -flush >/dev/null 2>&1 || true
  /System/Library/CoreServices/pbs -update >/dev/null 2>&1 || true
}

pretty_key() { # ^~@c → ⌃⌥⌘C
  local k=$1 out=""
  [[ $k == *^* ]] && out+="⌃"; [[ $k == *~* ]] && out+="⌥"
  [[ $k == *\$* ]] && out+="⇧"; [[ $k == *@* ]] && out+="⌘"
  k=${k//[\^~@\$]/}
  printf '%s%s' "$out" "$(printf '%s' "$k" | tr '[:lower:]' '[:upper:]')"
}

install() {
  [ "$(uname)" = Darwin ] || die "install is macOS only"
  local key="^~@c" a copy
  for a in "$@"; do
    case $a in
      --key=*) key=${a#--key=} ;;
      *) die "unknown option '$a' for install" ;;
    esac
  done
  [[ $key == none || $key =~ ^[\^~@\$]+[a-z0-9]$ ]] || die "--key takes modifiers (^ ~ @ \$) and a letter, e.g. ^~@c, or none"
  copy=$(installed_copy)
  write_workflow "$MENU_ITEM" files "exec /bin/bash '$copy' -- \"\$@\""
  write_workflow "$KEY_ITEM" none "exec /bin/bash '$copy'"
  set_key "$KEY_ITEM" "$key"
  refresh_services
  echo "added \"$MENU_ITEM\": right-click files or folders in Finder → Quick Actions"
  if [ "$key" != none ]; then
    echo "added $(pretty_key "$key"): copies Finder's selection, or the open folder when nothing is selected"
  fi
  echo "the first time, macOS asks to let the Quick Action control Finder: allow it"
}

uninstall() {
  rm -rf "$SERVICES/$MENU_ITEM.workflow" "$SERVICES/$KEY_ITEM.workflow"
  set_key "$KEY_ITEM" none
  refresh_services
  [ -d "$TOOLBAR_APP" ] && rm -rf "$TOOLBAR_APP" && echo "removed $TOOLBAR_APP (drag its button out of the toolbar)"
  echo "removed the Copy Path Quick Actions"
}

status() {
  local w key
  for w in "$MENU_ITEM" "$KEY_ITEM"; do
    if [ -d "$SERVICES/$w.workflow" ]; then echo "installed: $w"; else echo "missing:   $w"; fi
  done
  key=$(defaults export pbs - 2>/dev/null | plutil -extract "NSServicesStatus.(null) - $KEY_ITEM - runWorkflowAsService.key_equivalent" raw - 2>/dev/null || true)
  [ -n "$key" ] && echo "shortcut:  $(pretty_key "$key")"
  [ -d "$TOOLBAR_APP" ] && echo "toolbar:   $TOOLBAR_APP"
  return 0
}

toolbar() {
  [ "$(uname)" = Darwin ] || die "toolbar is macOS only"
  local copy; copy=$(installed_copy)
  mkdir -p "$(dirname "$TOOLBAR_APP")"
  rm -rf "$TOOLBAR_APP"
  osacompile -o "$TOOLBAR_APP" -e "do shell script \"/bin/bash \" & quoted form of \"$copy\" & \" >/dev/null 2>&1\"" 2>/dev/null \
    || die "osacompile failed"
  # No Dock icon or menu while it runs.
  /usr/libexec/PlistBuddy -c "Add :LSUIElement bool true" "$TOOLBAR_APP/Contents/Info.plist" 2>/dev/null || true
  # Editing Info.plist breaks osacompile's signature; an app with a broken one won't run.
  codesign -f -s - "$TOOLBAR_APP" 2>/dev/null || die "couldn't sign $TOOLBAR_APP"
  echo "made $TOOLBAR_APP"
  echo "hold ⌘ and drag it from the Finder window that opened into Finder's toolbar"
  open -R "$TOOLBAR_APP"
}

# -------------------------------------------------------------------- main --

full=false raw=false cd=false line=false json=false print=false
paths=()
case "${1:-}" in
  -h|--help) usage; exit 0 ;;
  install) shift; install "$@"; exit ;;
  uninstall) uninstall; exit ;;
  toolbar) toolbar; exit ;;
  status) status; exit ;;
esac
while [ $# -gt 0 ]; do
  case $1 in
    --full) full=true ;;
    --raw) raw=true ;;
    --cd) cd=true ;;
    --line) line=true ;;
    --json) json=true ;;
    --print) print=true ;;
    --) shift; paths+=("$@"); break ;;
    -*) die "unknown option '$1' (see --help)" ;;
    *) paths+=("$1") ;;
  esac
  shift
done
copy_paths ${paths[@]+"${paths[@]}"}
