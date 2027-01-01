package sandbox

import (
	"fmt"
	"strings"
)

// Exit codes of the tool scripts. The Go side composes the message for the agent from them.
const (
	exitBinary         = 3  // the target is not a text file
	exitNotFound       = 4  // no such file or directory
	exitUnreadable     = 5  // the target or a command could not be read or written
	exitOutsideProject = 6  // the path resolves outside the project
	exitWriteFailed    = 7  // a write, move or decode failed
	exitNoWorkdir      = 8  // the work directory does not exist
	exitNoGroupFile    = 10 // the command has not written its process group yet
)

// scriptPrelude starts every tool command. Its arguments are the process-group file, the project root and the
// target path, then the arguments of the tool (shifted away). It writes the process group of the command to the
// group file, so Cancel can kill the whole group inside the sandbox, and it refuses a target whose resolved path
// (symlinks included) leaves the project. The group of the command is the one the broker's timeout made: reading
// the parent's pid is not enough, because GNU timeout leads the group itself.
const scriptPrelude = `pgidfile=$1; root=$2; target=$3; shift 3
rest=$(cat /proc/$$/stat 2>/dev/null) || rest=
case "$rest" in
  *") "*)
    rest=${rest##*) }
    rest=${rest#* }
    rest=${rest#* }
    pgid=${rest%% *}
    ;;
  *) pgid=$$ ;;
esac
case "$pgid" in ''|*[!0-9]*) pgid=$$ ;; esac
printf '%s\n' "$pgid" > "$pgidfile" 2>/dev/null || :
p=$(realpath -m -- "$target" 2>/dev/null) || exit 6
case "$p" in "$root"|"$root"/*) ;; *) exit 6 ;; esac
textfile() {
  LC_ALL=C grep -qI '' -- "$1" 2>/dev/null || return 1
  if command -v iconv >/dev/null 2>&1; then
    iconv -f UTF-8 -t UTF-8 < "$1" >/dev/null 2>&1 || return 1
  fi
  return 0
}
`

// readScriptTail reads a text file and prints the requested lines, cut at the byte limit. Exit codes: 0 with the
// content, 3 for a binary file, 4 for a missing file, 5 for an unreadable one. Arguments: offset, limit, bytes.
const readScriptTail = `[ -f "$p" ] || exit 4
[ -r "$p" ] || exit 5
[ -s "$p" ] || exit 0
textfile "$p" || exit 3
sed -n "$1,$(( $1 + $2 - 1 ))p" -- "$p" | head -c "$3"
exit 0
`

// writePartScriptTail writes one base64 part of a file to the temporary target. Arguments: temp path, data, first
// (1 to start the file, 0 to append).
const writePartScriptTail = `tmp=$1; data=$2; first=$3
mkdir -p -- "$(dirname -- "$p")" 2>/dev/null || exit 5
if [ "$first" = 1 ]; then
  printf '%s' "$data" | base64 -d > "$tmp" 2>/dev/null || exit 7
else
  printf '%s' "$data" | base64 -d >> "$tmp" 2>/dev/null || exit 7
fi
`

// finishScriptTail puts the temporary file in place with one rename, keeping the mode of the file it replaces.
// Argument: temp path.
const finishScriptTail = `tmp=$1
if [ -e "$p" ]; then chmod --reference="$p" "$tmp" 2>/dev/null || :; fi
mv -- "$tmp" "$p" 2>/dev/null || exit 7
`

// cleanupScriptTail removes a temporary file. Argument: temp path.
const cleanupScriptTail = `rm -f -- "$1" 2>/dev/null || :
`

// listScriptTail lists a directory or a file. The shell-escape quoting keeps names with spaces, quotes and
// newlines on one line each.
const listScriptTail = `if [ ! -e "$p" ]; then exit 4; fi
if [ ! -r "$p" ]; then exit 5; fi
LC_ALL=C ls -lA --quoting-style=shell-escape -- "$p" 2>/dev/null || exit 5
`

// searchScriptTail runs grep over a directory or file into a temporary file, then prints at most lim lines.
// grep gets the scope relative to the project root with -H, so every answer line is "path:line:text" with a
// project-relative path, also when the scope is one file (without -H grep names a lone file operand nothing).
// Arguments: query, flags (-F or -E), limit, result file.
const searchScriptTail = `q=$1; flags=$2; lim=$3; out=$4
if [ ! -e "$p" ]; then exit 4; fi
case "$p" in "$root") rel=. ;; *) rel=${p#"$root"/} ;; esac
LC_ALL=C grep -r -n -I -H "$flags" -e "$q" -- "$rel" > "$out" 2> "$out.err"
rc=$?
if [ "$rc" -eq 2 ]; then
  cat "$out.err" 2>/dev/null >&2
  rm -f -- "$out" "$out.err" 2>/dev/null || :
  exit 5
fi
head -n "$lim" -- "$out" 2>/dev/null || :
rm -f -- "$out" "$out.err" 2>/dev/null || :
exit 0
`

// editSizeScriptTail prints the size of a text file. Exit codes: 4 missing, 5 unreadable.
const editSizeScriptTail = `[ -f "$p" ] || exit 4
[ -r "$p" ] || exit 5
wc -c < "$p" 2>/dev/null || exit 5
`

// editSliceScriptTail reads one byte range of a file. The first slice also refuses a binary file. Arguments:
// skip, count.
const editSliceScriptTail = `skip=$1; count=$2
if [ "$skip" -eq 0 ]; then
  [ -f "$p" ] || exit 4
  [ -r "$p" ] || exit 5
  textfile "$p" || exit 3
fi
tail -c +$(( skip + 1 )) -- "$p" | head -c "$count"
exit 0
`

// runScript is the wrapper of sandbox_run_command. It records the process group, changes to the work directory,
// runs the command in a subshell (so its own `exit` does not end the wrapper), and reports the exit code and the
// bounded head and tail of both streams: a line of the four byte counts, then the kept bytes of stdout and stderr
// in base64, so byte counts survive the JSON layer of the broker even for invalid UTF-8 output. A TERM (the
// broker's timeout or a cancel) makes it report the partial output at once and kill the whole group, so children
// that ignore TERM die too.
var runScript = scriptPrelude + fmt.Sprintf(`out=$1; err=$2; cmd=$3
cd -- "$p" || exit 8
snap() {
  if [ "$3" -gt %d ]; then
    { head -c %d -- "$1" 2>/dev/null; tail -c %d -- "$1" 2>/dev/null; } > "$2" 2>/dev/null || :
  else
    cat -- "$1" 2>/dev/null > "$2" || :
  fi
}
frame() {
  os=$(wc -c < "$out" 2>/dev/null || echo 0)
  es=$(wc -c < "$err" 2>/dev/null || echo 0)
  snap "$out" "$out.b" "$os"
  snap "$err" "$err.b" "$es"
  obs=$(wc -c < "$out.b" 2>/dev/null || echo 0)
  ebs=$(wc -c < "$err.b" 2>/dev/null || echo 0)
  printf '%%s %%s %%s %%s\n' "$os" "$es" "$obs" "$ebs"
  base64 -w 0 -- "$out.b" 2>/dev/null || :
  printf '\n'
  base64 -w 0 -- "$err.b" 2>/dev/null || :
  printf '\n'
}
trap 'frame; rm -f -- "$pgidfile" "$out" "$err" "$out.b" "$err.b"; kill -s KILL 0' TERM
( eval "$cmd" ) > "$out" 2> "$err"
status=$?
frame
rm -f -- "$pgidfile" "$out" "$err" "$out.b" "$err.b"
exit "$status"
`, 2*streamSliceBytes, streamSliceBytes, streamSliceBytes)

// killScript kills the process group recorded in the group file: TERM first, then KILL after a short grace, so a
// command that started its own children or ignores TERM leaves nothing running. It waits briefly for the group
// file, which a call writes as its first action, and exits with exitNoGroupFile when the file is not there yet:
// the caller then asks again. Arguments: group file, output capture, error capture.
var killScript = fmt.Sprintf(`pgidfile=$1; outfile=$2; errfile=$3
i=0
while [ "$i" -lt 20 ] && [ ! -s "$pgidfile" ]; do
  sleep 0.05
  i=$((i + 1))
done
p=$(cat -- "$pgidfile" 2>/dev/null) || p=
case "$p" in ''|*[!0-9]*) exit %d ;; esac
kill -s TERM -- "-$p" 2>/dev/null || kill -s TERM "-$p" 2>/dev/null || kill -s TERM "$p" 2>/dev/null || exit 0
i=0
while [ "$i" -lt 20 ]; do
  kill -0 -- "-$p" 2>/dev/null || break
  sleep 0.1
  i=$((i + 1))
done
kill -s KILL -- "-$p" 2>/dev/null || kill -s KILL "-$p" 2>/dev/null || kill -s KILL "$p" 2>/dev/null || :
rm -f -- "$pgidfile" "$outfile" "$errfile" "$outfile.b" "$errfile.b" 2>/dev/null || :
exit 0
`, exitNoGroupFile)

// scriptCommand builds the argv of one tool command: the script and its arguments as separate arguments, so no
// content ever becomes part of a shell text.
func scriptCommand(script string, args ...string) []string {
	argv := make([]string, 0, 4+len(args))
	argv = append(argv, "sh", "-c", script, "sh")
	argv = append(argv, args...)
	return argv
}

// joinScript concatenates a prelude and a tail into one script.
func joinScript(parts ...string) string { return strings.Join(parts, "") }
