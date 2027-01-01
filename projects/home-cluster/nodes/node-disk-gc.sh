#!/usr/bin/env bash
# Removes build and test leftovers from a workstation node.
#
# On 2026-11-23 these leftovers filled node-1's root filesystem. The kubelet
# then tainted the node for disk pressure and left 22 pods Pending. The script
# lists and, with --apply, removes only these six kinds of file:
#
#   1. Go build cache files not modified for --go-days (default 3), under
#      GOCACHE, and then the oldest files until the cache is at most
#      --go-max-gib (default 4) GiB. Go refreshes a file's time each time a
#      build uses it, so an active cache never ages; the size cap limits it.
#      The directory must hold Go's README marker. The fuzz corpus (fuzz/)
#      stays. Symlinks are not followed.
#   2. Test directories /tmp/pgdata* and /tmp/tmp* (direct children of
#      GC_TMP_DIR, owned by the caller, not symlinks) that are older than
#      --tmp-hours (default 12) and hold no newer file. A directory stays if
#      any of these name it, in any process the caller can read:
#        - an open file, the working directory or the executable
#        - a mapped file (/proc/PID/maps), such as a library
#        - a command-line argument or an environment value (TMPDIR=...)
#        - a bound unix socket path (/proc/net/unix)
#      A directory also stays if a postgres process names it, if a mount
#      point lies under it, if it is the source of a bind mount (another
#      mount of the same filesystem shows the directory or a path inside it),
#      or if its name holds a newline. The scan runs again right before each
#      removal if the last scan is more than 2 s old. Removal never crosses a
#      mount point. Paths are real paths: GC_TMP_DIR is resolved first, so a
#      symlinked path cannot hide a mount point.
#      A subdirectory that the caller cannot read hides its files from the age
#      check. With --apply, the script opens it with chmod, checks again, and
#      puts the old mode back if it keeps the directory. A dry run keeps it.
#      Known gaps: a process that holds a directory only by a relative path (a
#      unix socket bound with a relative path, a relative argument after a
#      chdir) is not seen, a process that is not dumpable (a setuid program)
#      is not seen, a mount in another mount namespace is not seen (the mount
#      table is the caller's own), and a command-line argument or environment
#      value that names the directory through a symlink is not matched (open
#      files, working directories and mappings are real paths, so they match).
#   3. Bazel disk cache files (ac/ and cas/ only) not modified for
#      --bazel-days (default 7), under BAZEL_DISK_CACHE.
#   4. Claude Code session directories GC_SCRATCH_DIR/<project>/<session>
#      (default GC_SCRATCH_DIR: <GC_TMP_DIR>/claude-<uid>) that hold no file
#      modified in --scratch-days (default 3). They hold each session's
#      scratchpad. Only this shape matches: a project name that starts with
#      - (Claude Code's escaped working directory) and a session name that is
#      a UUID. Other trees in the root, such as bundled-skills/<version> or a
#      virtualenv, stay. The same in-use, mount and ownership checks as for the
#      test directories apply.
#   5. Bazel repository cache entries not used for --bazel-repo-days (default
#      7), under BAZEL_REPO_CACHE, and then the oldest entries until the cache
#      is at most --bazel-repo-max-gib (default 8) GiB. An entry is one
#      download (content_addressable/<type>/<hash>) or one extracted repository
#      (contents/<hash>/<id>), and it goes as a whole: output bases link to the
#      extracted repositories, and the files in them have the old times of
#      their archives. Bazel sets the time of the download, or of
#      <id>.recorded_inputs, at each cache hit. The script follows Bazel's own
#      garbage collection (LocalRepoContentsCache.java, 9.4.0): it takes
#      Bazel's lock contents/gc_lock, moves the entries to contents/_trash,
#      releases the lock and deletes them. A running Bazel command holds the
#      lock, and the script then removes nothing. An entry that a process uses
#      stays (the /proc checks of the test directories).
#   6. Idle Bazel output bases under BAZEL_OUTPUT_USER_ROOT that no Bazel
#      command used for --bazel-output-days (default 2), and then the oldest
#      idle ones until the rest are at most --bazel-output-max-gib (default 8)
#      GiB. Bazel makes one for each worktree and never removes it. Only a
#      directory named by 32 hex digits that holds Bazel's README marker
#      matches, so install/ stays. The last use is the newest time among the
#      files that each Bazel command or server writes at the top of the
#      directory. An output base stays if a Bazel server for it is alive
#      (server/server.pid.txt), if a Bazel command holds its lock, or if the
#      in-use and mount checks of the test directories match. Just before the
#      removal, the script takes Bazel's lock, checks again and holds the lock
#      until the directory is gone.
#
# It touches nothing else. node-disk-gc@<user>.timer runs it with --apply every 6 h.
# Dry run is the default.
# It refuses to run as root, with no exception, and it needs HOME to be an
# absolute path.
#
# Usage:
#   node-disk-gc.sh [--apply] [--go-days N] [--go-max-gib N] [--tmp-hours N]
#                   [--bazel-days N] [--bazel-repo-days N]
#                   [--bazel-repo-max-gib N] [--bazel-output-days N]
#                   [--bazel-output-max-gib N] [--scratch-days N]
#
# Environment:
#   GOCACHE            Go build cache (default: ~/.cache/go-build)
#   BAZEL_DISK_CACHE   Bazel disk cache (default: ~/.cache/bazel/disk_cache)
#   BAZEL_REPO_CACHE   Bazel repository cache (default: ~/.cache/bazel/repository_cache)
#   BAZEL_OUTPUT_USER_ROOT  Directory that holds the Bazel output bases
#                      (default: ~/.cache/bazel/_bazel_<user>)
#   GC_TMP_DIR         Directory that holds the test directories (default: /tmp)
#   GC_SCRATCH_DIR     Claude Code session root (default: <GC_TMP_DIR>/claude-<uid>)
set -euo pipefail

scratch_only=false
apply=false
go_days=3
tmp_hours=12
bazel_days=7
bazel_repo_days=7
bazel_repo_max_gib=8
bazel_output_days=2
bazel_output_max_gib=8
go_max_gib=4
scratch_days=3

usage() {
	echo "usage: ${0##*/} [--apply] [--go-days N] [--go-max-gib N] [--tmp-hours N] [--bazel-days N] [--bazel-repo-days N] [--bazel-repo-max-gib N] [--bazel-output-days N] [--bazel-output-max-gib N] [--scratch-days N]" >&2
	exit 2
}

# A whole number of at most 6 digits, without leading zeros (bash reads 08 as
# an octal error, and a huge number wraps around in the minutes arithmetic).
number() {
	[[ "$1" =~ ^(0|[1-9][0-9]{0,5})$ ]] || {
		echo "not a number: $1" >&2
		usage
	}
}

while [[ $# -gt 0 ]]; do
	case "$1" in
	--scratch-only) scratch_only=true ;;
	--apply) apply=true ;;
	--go-days | --go-max-gib | --tmp-hours | --bazel-days | --bazel-repo-days | --bazel-repo-max-gib | --bazel-output-days | --bazel-output-max-gib | --scratch-days)
		[[ $# -ge 2 ]] || usage
		number "$2"
		case "$1" in
		--go-days) go_days=$2 ;;
		--go-max-gib) go_max_gib=$2 ;;
		--scratch-days)
			[[ "$2" != 0 ]] || {
				echo "--scratch-days must be at least 1" >&2
				usage
			}
			scratch_days=$2
			;;
		--tmp-hours)
			[[ "$2" != 0 ]] || {
				echo "--tmp-hours must be at least 1" >&2
				usage
			}
			tmp_hours=$2
			;;
		--bazel-days) bazel_days=$2 ;;
		--bazel-repo-days) bazel_repo_days=$2 ;;
		--bazel-repo-max-gib) bazel_repo_max_gib=$2 ;;
		--bazel-output-days) bazel_output_days=$2 ;;
		--bazel-output-max-gib) bazel_output_max_gib=$2 ;;
		esac
		shift
		;;
	-h | --help) usage ;;
	*)
		echo "unknown argument: $1" >&2
		usage
		;;
	esac
	shift
done

# Root is refused with no exception: as root, -uid would match root-owned
# directories, and rm ignores permission barriers. The user ids come from the
# kernel (/proc/self/status). Not from $EUID: bash imports EUID from the
# environment, so a caller could set it. Not from id: a shim or an exported
# function named id could answer for it.
proc_ruid=""
proc_euid=""
uid_found=false
while read -r key proc_ruid proc_euid _; do
	if [[ "$key" == "Uid:" ]]; then
		uid_found=true
		break
	fi
done </proc/self/status
if ! $uid_found || [[ ! "$proc_ruid" =~ ^[0-9]+$ || ! "$proc_euid" =~ ^[0-9]+$ ]]; then
	echo "cannot read the user ids from /proc/self/status" >&2
	exit 2
fi
if [[ "$proc_ruid" -eq 0 || "$proc_euid" -eq 0 ]]; then
	echo "run as the node operator, not as root" >&2
	exit 2
fi

if [[ -z "${HOME:-}" || "$HOME" != /* ]]; then
	echo "HOME must be an absolute path: '${HOME:-}'" >&2
	exit 2
fi

go_cache="${GOCACHE:-$HOME/.cache/go-build}"
bazel_cache="${BAZEL_DISK_CACHE:-$HOME/.cache/bazel/disk_cache}"
repo_cache="${BAZEL_REPO_CACHE:-$HOME/.cache/bazel/repository_cache}"
output_root="${BAZEL_OUTPUT_USER_ROOT:-$HOME/.cache/bazel/_bazel_$(id -un 2>/dev/null || echo "$proc_euid")}"
tmp_root="${GC_TMP_DIR:-/tmp}"
mountinfo=/proc/self/mountinfo

# The directory that holds the test directories: an absolute path with no
# trailing slash.
if [[ "$tmp_root" != /* || "$tmp_root" == / || "$tmp_root" == */ ]]; then
	echo "GC_TMP_DIR must be an absolute path without a trailing slash, and not /: $tmp_root" >&2
	exit 2
fi

# The real path of a directory. bash keeps a leading // (for example from
# /proc/self/root/tmp), which would defeat the string comparisons below, so
# the extra slashes go.
realdir() {
	local dir
	dir="$(cd "$1" 2>/dev/null && pwd -P)" || return 1
	while [[ "$dir" == //* ]]; do dir=${dir#/}; done
	printf '%s\n' "$dir"
}

# Real paths: a symlink in a path must not hide a mount point, and the checks
# on HOME must see through one.
home_real="$(realdir "$HOME" || true)"
if [[ -z "$home_real" ]]; then
	echo "HOME is not a directory: $HOME" >&2
	exit 2
fi
tmp_real="$(realdir "$tmp_root" || true)"

# Neither / nor the home directory nor a directory that holds it.
holds_home() {
	[[ "$1" == / || "$1" == "$home_real" || "$home_real" == "$1"/* ]]
}

if [[ -n "$tmp_real" ]] && holds_home "$tmp_real"; then
	echo "GC_TMP_DIR must not be / or the home directory or a directory that holds it: $tmp_root" >&2
	exit 2
fi

# From here on, every path in the test directories is a real path.
[[ -z "$tmp_real" ]] || tmp_root=$tmp_real

removed_bytes=0
removed_dirs=0

write_metrics() {
	if $scratch_only && $apply && [[ -n "${STATE_DIRECTORY:-}" ]]; then
		{
			echo "claude_scratch_removed_sessions $removed_dirs"
			echo "claude_scratch_freed_bytes $removed_bytes"
			echo "claude_scratch_cleanup_failed $1"
		} >"$STATE_DIRECTORY/cleanup.tmp"
		mv -- "$STATE_DIRECTORY/cleanup.tmp" "$STATE_DIRECTORY/cleanup.prom"
	fi
}

finish() {
	local status=$?
	if [[ -n "${scratch:-}" ]]; then rm -rf -- "$scratch"; fi
	if ((status != 0)); then write_metrics 1; fi
}
scratch=
trap finish EXIT

# The checks below read /proc and the mount table. Without them the script
# cannot tell what is in use, so it stops.
if [[ ! -r "$mountinfo" || ! -r /proc/self/maps || ! -r /proc/net/unix ]]; then
	echo "cannot read /proc or the mount table: $mountinfo" >&2
	exit 2
fi

human() {
	awk -v b="$1" 'BEGIN {
		split("B KiB MiB GiB TiB", u, " ")
		i = 1
		while (b >= 1024 && i < 5) { b /= 1024; i++ }
		printf "%.1f %s", b, u[i]
	}'
}

root_usage() {
	df -h --output=used,avail,pcent / | awk 'NR == 2 { print "used " $1 ", available " $2 ", " $3 }'
}

total_bytes=0
sweep_failed=0

mode=dry-run
$apply && mode=apply
echo "node-disk-gc: $mode"
echo "root filesystem before: $(root_usage)"

scratch="$(mktemp -d)"

# The total size of the files in a null separated list. A file that vanished
# since the list was made counts as 0.
file_bytes() {
	local list=$1
	[[ -s "$list" ]] || {
		echo 0
		return
	}
	{ xargs -0 stat -c %s 2>/dev/null <"$list" || true; } | awk '{ s += $1 } END { print s + 0 }'
}

report_files() {
	local label=$1 list=$2
	local count bytes
	count=$(tr -cd '\0' <"$list" | wc -c)
	bytes=$(file_bytes "$list")
	echo "$label: $count files, $(human "$bytes")"
	total_bytes=$((total_bytes + bytes))
	if $apply && [[ "$count" -gt 0 ]]; then
		if xargs -0 rm -f <"$list"; then
			removed_bytes=$((removed_bytes + bytes))
		else
			echo "  failed: some files in $label"
		fi
	fi
}

# 1. Go build cache. Go refreshes a used entry's time, so an old file is unused.
# The list is sorted oldest first. A file goes when it is older than the age
# limit, or while the files that remain are larger than the size cap.
# The path loses its trailing slashes, and it must not be the home directory or
# a directory that holds it.
while [[ "$go_cache" == */ ]]; do go_cache=${go_cache%/}; done
go_real="$(realdir "$go_cache" || true)"
if ! $scratch_only && [[ "$go_cache" == /* && -n "$go_real" && -f "$go_real/README" ]] && ! holds_home "$go_real" &&
	grep -q "cached build artifacts from the Go build system" "$go_real/README"; then
	find "$go_real" -xdev -type f ! -name README ! -name trim.txt ! -path "$go_real/fuzz/*" \
		-printf '%T@\t%s\t%p\0' 2>/dev/null | LC_ALL=C sort -z -n |
		LC_ALL=C awk -v cutoff="$(($(date +%s) - go_days * 86400))" -v cap="$((go_max_gib * 1073741824))" '
			BEGIN { RS = "\0"; ORS = "\0" }
			{
				t = $0; sub(/\t.*/, "", t)
				rest = substr($0, length(t) + 2)
				s = rest; sub(/\t.*/, "", s)
				time[NR] = t + 0; size[NR] = s + 0; path[NR] = substr(rest, length(s) + 2)
				total += size[NR]
			}
			END {
				for (i = 1; i <= NR; i++) {
					if (time[i] >= cutoff && total <= cap) break
					print path[i]
					total -= size[i]
				}
			}' >"$scratch/go" || true
	report_files "Go build cache $go_real (older than $go_days days, or over $go_max_gib GiB)" "$scratch/go"
else
	echo "Go build cache $go_cache: skipped (not a Go build cache, or it holds the home directory)"
fi

# 2. Test directories.
#
# held holds one line for each path that a process uses. The match is a
# substring match, so it can only keep too much. A newline inside a path splits
# it into two lines, which is why a directory name with a newline stays.
held="$scratch/held"
postgres="$scratch/postgres"
held_at=0

scan() {
	: >"$held"
	local proc
	for proc in /proc/[0-9]*; do
		{
			readlink "$proc"/fd/* "$proc/cwd" "$proc/exe" 2>/dev/null || true
			# Mapped files: the sixth column onward of /proc/PID/maps.
			awk '{ $1 = $2 = $3 = $4 = $5 = ""; sub(/^ +/, ""); if ($0 != "") print }' "$proc/maps" 2>/dev/null || true
			tr '\0' '\n' 2>/dev/null <"$proc/cmdline" || true
			tr '\0' '\n' 2>/dev/null <"$proc/environ" || true
		} >>"$held"
	done
	# Bound unix sockets show as socket:[inode] in fd. Their path is the
	# eighth column of /proc/net/unix.
	cut -d' ' -f8- /proc/net/unix 2>/dev/null >>"$held" || true
	pgrep -a postgres >"$postgres" 2>/dev/null || true
	held_at=$SECONDS
}

# Scan again when the last scan is older than 2 s.
rescan() {
	if [[ $((SECONDS - held_at)) -ge 2 ]]; then
		scan
	fi
}

in_use() {
	local dir=$1
	grep -qF -- "$dir" "$held" || grep -qF -- "$dir" "$postgres"
}

# Succeeds when a mount point is the directory or lies under it. Field 5 of
# the mount table is the mount point; the kernel writes a space, tab, newline
# or backslash in it as an octal escape.
has_mount() {
	DIR=$1 awk '
		function unescape(s,   out, n) {
			out = ""
			while (match(s, /\\[0-7][0-7][0-7]/)) {
				n = substr(s, RSTART + 1, 1) * 64 + substr(s, RSTART + 2, 1) * 8 + substr(s, RSTART + 3, 1)
				out = out substr(s, 1, RSTART - 1) sprintf("%c", n)
				s = substr(s, RSTART + RLENGTH)
			}
			return out s
		}
		BEGIN { dir = ENVIRON["DIR"] }
		{
			m = unescape($5)
			if (m == dir || index(m, dir "/") == 1) { found = 1; exit }
		}
		END { exit !found }
	' "$mountinfo"
}

# Succeeds when another mount of the same filesystem shows the directory or a
# path inside it, or a path that holds it (a bind mount whose source is the
# directory). The directory's own mount is the longest mount point that holds
# it. Field 3 of the mount table is the device, and field 4 is the root of the
# mount within the filesystem. A mount of the whole filesystem (root /) counts,
# so the script keeps too much, never too little.
is_bind_source() {
	DIR=$1 awk '
		function unescape(s,   out, n) {
			out = ""
			while (match(s, /\\[0-7][0-7][0-7]/)) {
				n = substr(s, RSTART + 1, 1) * 64 + substr(s, RSTART + 2, 1) * 8 + substr(s, RSTART + 3, 1)
				out = out substr(s, 1, RSTART - 1) sprintf("%c", n)
				s = substr(s, RSTART + RLENGTH)
			}
			return out s
		}
		BEGIN { dir = ENVIRON["DIR"]; best = -1 }
		{
			dev[NR] = $3; root[NR] = unescape($4); mp[NR] = unescape($5)
			if ((mp[NR] == "/" || mp[NR] == dir || index(dir, mp[NR] "/") == 1) && length(mp[NR]) >= best) {
				best = length(mp[NR]); own = NR
			}
		}
		END {
			if (!own) exit 1
			rel = (mp[own] == "/") ? dir : substr(dir, length(mp[own]) + 1)
			path = (root[own] == "/") ? rel : root[own] rel
			for (i = 1; i <= NR; i++) {
				if (i == own || dev[i] != dev[own]) continue
				r = root[i]
				if (r == "/" || r == path || index(path, r "/") == 1 || index(r, path "/") == 1) found = 1
			}
			exit !found
		}
	' "$mountinfo"
}

# Prints the reason that a directory must stay, or nothing.
keep_reason() {
	local dir=$1
	if has_mount "$dir"; then
		echo "mount"
	elif is_bind_source "$dir"; then
		echo "mount source"
	elif in_use "$dir"; then
		echo "in use"
	fi
}

# Prints a file under the directory that is newer than the age limit. The
# errors of find (an unreadable subdirectory) go to $scratch/err.
newer_file() {
	LC_ALL=C find "$1" -mmin "-$age_min" -print -quit 2>"$scratch/err" || true
}

# Opens the unreadable subdirectories that find reports, one at a time, and
# records each one's mode in $scratch/modes (a path and a mode, null
# separated). Prints a newer file when the check then finds one. Stops at a
# directory it cannot open or parse; $scratch/err then still holds the error.
open_and_check() {
	local dir=$1 newer path mode
	for _ in $(seq 1 200); do
		newer=$(newer_file "$dir")
		if [[ -n "$newer" || ! -s "$scratch/err" ]]; then
			echo "$newer"
			return
		fi
		path=$(sed -n "s/^find: '\(.*\)': Permission denied\$/\1/p" "$scratch/err" | head -n 1)
		if [[ -z "$path" || ! -d "$path" || "$path" != "$dir"/* ]]; then
			return
		fi
		mode=$(stat -c %a -- "$path") || return
		printf '%s\0%s\0' "$path" "$mode" >>"$scratch/modes"
		chmod u+rwX -- "$path" 2>/dev/null || return
	done
}

# Puts back the modes that open_and_check changed, last change first.
restore_modes() {
	local path mode
	local -a paths=() modes=()
	while IFS= read -r -d '' path && IFS= read -r -d '' mode; do
		paths+=("$path")
		modes+=("$mode")
	done <"$scratch/modes"
	local i
	for ((i = ${#paths[@]} - 1; i >= 0; i--)); do
		chmod "${modes[i]}" -- "${paths[i]}" 2>/dev/null || true
	done
	: >"$scratch/modes"
}

# Checks one candidate directory and, with --apply, removes it. It stays
# when it is in use, holds a mount, or holds a file newer than $age_min
# minutes. Adds to sweep_count and sweep_total.
sweep_dir() {
	local dir=$1 reason newer size
	if [[ "$dir" == *$'\n'* ]]; then
		printf '  keep (name has a newline): %q\n' "$dir"
		return
	fi
	reason=$(keep_reason "$dir")
	if [[ -n "$reason" ]]; then
		echo "  keep ($reason): $dir"
		return
	fi
	# A subdirectory that the caller cannot read hides its files from the
	# age check. With --apply, open each one with chmod, check again, and
	# put the old modes back if the directory stays.
	: >"$scratch/modes"
	newer=$(newer_file "$dir")
	if [[ -z "$newer" && -s "$scratch/err" ]]; then
		if ! $apply; then
			echo "  keep (unreadable; --apply opens it first): $dir"
			return
		fi
		newer=$(open_and_check "$dir")
		if [[ -z "$newer" && -s "$scratch/err" ]]; then
			restore_modes
			echo "  keep (unreadable): $dir"
			return
		fi
	fi
	if [[ -n "$newer" ]]; then
		restore_modes
		echo "  keep (newer file): $dir"
		return
	fi
	size=$(du -sB1 "$dir" 2>/dev/null | awk '{ print $1 }' || true)
	size=${size:-0}
	echo "  $dir $(human "$size")"
	sweep_count=$((sweep_count + 1))
	sweep_total=$((sweep_total + size))
	if $apply; then
		# The scan is a snapshot from before du and any earlier removal.
		rescan
		reason=$(keep_reason "$dir")
		if [[ -n "$reason" ]]; then
			echo "  keep ($reason): $dir"
			return
		fi
		if [[ -n "${SCRATCH_OBSERVER_FD:-}" ]]; then
			printf '%s\n' "$dir" >&"$SCRATCH_OBSERVER_FD"
			read -r -u "$SCRATCH_OBSERVER_FD" reply
			if [[ "$reply" != clear ]]; then
				if [[ "$reply" == unknown ]]; then sweep_failed=1; fi
				restore_modes
				echo "  keep (host observer: $reply): $dir"
				return
			fi
		fi
		# Test databases make files read-only. u+rwX also opens an
		# unreadable subdirectory so that rm can enter it.
		chmod -R u+rwX -- "$dir" 2>/dev/null || true
		if rm -rf --one-file-system -- "$dir" 2>/dev/null && [[ ! -e "$dir" ]]; then
			removed_bytes=$((removed_bytes + size))
			removed_dirs=$((removed_dirs + 1))
			echo "Removed $dir ($size bytes)"
		else
			sweep_failed=1
			echo "  failed: $dir"
		fi
	fi
}

age_min=$((tmp_hours * 60))
sweep_count=0
sweep_total=0
if ! $scratch_only && [[ -n "$tmp_real" ]]; then
	scan
	while IFS= read -r -d '' dir; do
		[[ "$(dirname "$dir")" == "$tmp_root" ]] || continue
		[[ ! -L "$dir" ]] || continue
		[[ "$dir" != "$scratch" ]] || continue
		sweep_dir "$dir"
	done < <(find "$tmp_root" -mindepth 1 -maxdepth 1 -type d -uid "$proc_euid" \
		\( -name 'pgdata*' -o -name 'tmp*' \) -mmin "+$age_min" -print0 2>/dev/null)
fi
echo "Test directories in $tmp_root (older than $tmp_hours h): $sweep_count, $(human "$sweep_total")"
total_bytes=$((total_bytes + sweep_total))

# 4. Claude Code session directories: <root>/<project>/<session>. The root
# must be a real directory that the caller owns, not / and not the home
# directory or a directory that holds it.
scratch_root="${GC_SCRATCH_DIR:-$tmp_root/claude-$proc_euid}"
scratch_real="$(realdir "$scratch_root" || true)"
age_min=$((scratch_days * 1440))
sweep_count=0
sweep_total=0
if [[ "$scratch_root" == /* && ! -L "$scratch_root" && -n "$scratch_real" ]] && ! holds_home "$scratch_real" &&
	[[ "$(stat -c %u -- "$scratch_real")" == "$proc_euid" ]]; then
	scan
	find "$scratch_real" -mindepth 2 -maxdepth 2 -type d -uid "$proc_euid" \
		-path "$scratch_real/-*/*" -regextype posix-extended \
		-regex '.*/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}' -print0 >"$scratch/sessions" || sweep_failed=1
	while IFS= read -r -d '' dir; do
		[[ "$(dirname "$(dirname "$dir")")" == "$scratch_real" ]] || continue
		[[ ! -L "$dir" && ! -L "$(dirname "$dir")" ]] || continue
		if $scratch_only; then
			# A SessionStart waits here while removal is in progress.
			state=${STATE_DIRECTORY:-/var/lib/claude-scratch-gc}
			exec {lock_fd}>>"$state/completed/lock"
			flock -x "$lock_fd"
			marker="$state/completed/${dir##*/}"
			if [[ -n "${SCRATCH_OBSERVER_FD:-}" && ! -e "$marker.active" ]] &&
				{ [[ -f "$marker" ]] || [[ -f "$state/legacy-cutoff" && "$dir" -ot "$state/legacy-cutoff" ]]; }; then
				sweep_dir "$dir"
				if [[ ! -d "$dir" ]]; then rm -f -- "$state/completed/${dir##*/}"; fi
			fi
			exec {lock_fd}>&-
		elif [[ "$scratch_real" == /tmp/claude-1000 && -f /var/lib/claude-scratch-gc/legacy-cutoff ]]; then
			continue
		else
			sweep_dir "$dir"
		fi
	done <"$scratch/sessions"
	echo "Session directories in $scratch_real (no change in $scratch_days days): $sweep_count, $(human "$sweep_total")"
	total_bytes=$((total_bytes + sweep_total))
else
	echo "Session directories $scratch_root: skipped (missing, not owned by the caller, or it holds the home directory)"
fi

if $scratch_only; then
	write_metrics "$sweep_failed"
	exit "$sweep_failed"
fi

# 3. Bazel disk cache. Only ac/ and cas/ hold cache entries. The real path
# must be named disk_cache and must not be the home directory or hold it.
bazel_real="$(realdir "$bazel_cache" || true)"
if [[ "$bazel_cache" == /* && -n "$bazel_real" && "${bazel_real##*/}" == disk_cache ]] && ! holds_home "$bazel_real"; then
	: >"$scratch/bazel"
	for sub in ac cas; do
		if [[ -d "$bazel_real/$sub" ]]; then
			find "$bazel_real/$sub" -xdev -type f -mmin "+$((bazel_days * 1440))" -print0 >>"$scratch/bazel" 2>/dev/null || true
		fi
	done
	report_files "Bazel disk cache $bazel_real (older than $bazel_days days)" "$scratch/bazel"
else
	echo "Bazel disk cache $bazel_cache: skipped (not a disk_cache directory, or it holds the home directory)"
fi

# 5. Bazel repository cache. The arguments are the cache, the age limit in days,
# the size cap in GiB, true or false for --apply, the paths in use (from scan)
# and the result file, which gets the entry count, their bytes and the bytes
# removed. Python takes the lock, because Bazel uses POSIX record locks and
# flock(1) does not.
prune_repo_cache() {
	python3 -I - "$@" <<'PY'
import collections
import fcntl
import os
import re
import stat
import subprocess
import sys
import time
import uuid

root, days, cap_gib, apply, held_path, result_path = sys.argv[1:]
contents = os.path.join(root, "contents")
downloads = os.path.join(root, "content_addressable")
trash = os.path.join(contents, "_trash")
HASH = re.compile(r"[0-9a-f]{40,128}")


def subdirs(path):
    """The directories in path. A symlink is not one."""
    try:
        with os.scandir(path) as found:
            return [e.path for e in found if e.is_dir(follow_symlinks=False)]
    except OSError:
        return []


def last_use(entry):
    """The time that Bazel sets at each cache hit."""
    if entry.startswith(contents + os.sep):
        try:
            return os.lstat(entry + ".recorded_inputs").st_mtime
        except FileNotFoundError:
            # Bazel stopped before it finished the entry, and never uses it.
            return os.lstat(entry).st_ctime
    with os.scandir(entry) as found:
        return max((e.stat(follow_symlinks=False).st_mtime for e in found), default=0)


for path in (contents, downloads, trash):
    if os.path.islink(path):
        print(f"  keep all (a symlink): {path}")
        sys.exit(1)

entries = []
for parent in subdirs(contents):
    if HASH.fullmatch(os.path.basename(parent)):
        entries += subdirs(parent)
for parent in subdirs(downloads):
    entries += [e for e in subdirs(parent) if HASH.fullmatch(os.path.basename(e))]

# A download and an extracted repository can be hard links to one file. It
# counts once, and it is free when its last entry goes.
sizes, links, files, times = {}, collections.Counter(), {}, {}
for entry in entries:
    try:
        times[entry] = last_use(entry)
    except OSError:
        continue
    files[entry] = set()
    for top, _, names in os.walk(entry):
        for name in names:
            try:
                info = os.lstat(os.path.join(top, name))
            except OSError:
                continue
            if stat.S_ISREG(info.st_mode):
                sizes[info.st_ino] = info.st_size
                files[entry].add(info.st_ino)
    links.update(files[entry])

with open(held_path, "rb") as stream:
    held = stream.read()
total = sum(sizes.values())
cutoff = time.time() - int(days) * 86400
chosen = {}
for entry in sorted(times, key=times.get):
    if times[entry] >= cutoff and total <= int(cap_gib) * 1024**3:
        break
    if os.fsencode(entry) in held:
        print(f"  keep (in use): {entry}")
        continue
    links.subtract(files[entry])
    chosen[entry] = sum(sizes[i] for i in files[entry] if links[i] == 0)
    total -= chosen[entry]


def remove():
    """Removes the chosen entries and returns the bytes freed."""
    os.makedirs(trash, exist_ok=True)
    lock = os.open(
        os.path.join(contents, "gc_lock"), os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW, 0o644
    )
    try:
        fcntl.lockf(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except (BlockingIOError, PermissionError):
        print("  keep all (a Bazel command is running)")
        return 0
    # Under the lock, so that no command stages a file in the trash directory.
    # What is there now is left from a run that stopped.
    doomed = {os.path.join(trash, name): 0 for name in os.listdir(trash)}
    for entry, size in chosen.items():
        try:
            if last_use(entry) != times[entry]:
                continue  # Bazel used it after the scan.
            # A move to another directory needs write permission on the entry.
            os.chmod(entry, os.lstat(entry).st_mode | stat.S_IRWXU)
            if entry.startswith(contents + os.sep):
                # First, as in Bazel: without this file, the entry is not valid.
                try:
                    os.unlink(entry + ".recorded_inputs")
                except FileNotFoundError:
                    pass
            target = os.path.join(trash, str(uuid.uuid4()))
            os.rename(entry, target)
            doomed[target] = size
        except OSError as error:
            print(f"  failed: {entry}: {error.strerror}")
    os.close(lock)
    freed = 0
    for path, size in doomed.items():
        # A read-only directory would stop rm.
        for top, names, _ in os.walk(path):
            for name in names:
                inner = os.path.join(top, name)
                if not os.path.islink(inner):
                    os.chmod(inner, os.lstat(inner).st_mode | stat.S_IRWXU)
        subprocess.run(["rm", "-rf", "--one-file-system", "--", path], check=False)
        if os.path.lexists(path):
            print(f"  failed: {path}")
        else:
            freed += size
    return freed


planned = len(chosen), sum(chosen.values())
freed = remove() if apply == "true" and (chosen or subdirs(trash)) else 0
with open(result_path, "w") as stream:
    print(*planned, freed, file=stream)
PY
}

# The real path must be named repository_cache, the caller must own it, and it
# must not be the home directory or hold it.
repo_real="$(realdir "$repo_cache" || true)"
if [[ "$repo_cache" == /* && -n "$repo_real" && "${repo_real##*/}" == repository_cache ]] && ! holds_home "$repo_real" &&
	[[ "$(stat -c %u -- "$repo_real")" == "$proc_euid" ]]; then
	scan
	if prune_repo_cache "$repo_real" "$bazel_repo_days" "$bazel_repo_max_gib" "$apply" "$held" "$scratch/repo"; then
		read -r repo_count repo_bytes repo_removed <"$scratch/repo"
		echo "Bazel repository cache $repo_real (older than $bazel_repo_days days, or over $bazel_repo_max_gib GiB): $repo_count entries, $(human "$repo_bytes")"
		total_bytes=$((total_bytes + repo_bytes))
		removed_bytes=$((removed_bytes + repo_removed))
	else
		echo "  failed: Bazel repository cache $repo_real"
	fi
else
	echo "Bazel repository cache $repo_cache: skipped (not a repository_cache directory, not owned by the caller, or it holds the home directory)"
fi

# 6. Bazel output bases. "list ROOT" prints the last use in nanoseconds, the
# state (idle, or the reason to keep it) and the path of each output base.
# "remove BASE LAST_USE" removes one and prints removed, or the reason that it
# stays. Python takes the lock, as for the repository cache.
bazel_outputs() {
	python3 -I - "$@" <<'PY'
import errno
import fcntl
import os
import re
import stat
import subprocess
import sys

MARKER = b"This directory was generated by Bazel."
USED = ("command.log", "lock", "javalog.properties", "MODULE.bazel.lock", "server")


def is_output_base(path):
    if not re.fullmatch(r"[0-9a-f]{32}", os.path.basename(path)):
        return False
    try:
        info = os.lstat(path)
        if not stat.S_ISDIR(info.st_mode) or info.st_uid != os.geteuid():
            return False
        readme = os.path.join(path, "README")
        fd = os.open(readme, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        with open(fd, "rb") as stream:
            return stat.S_ISREG(os.fstat(fd).st_mode) and MARKER in stream.read(4096)
    except OSError:
        return False


def last_use(base, ignore_lock=False, fallback_mtime=None):
    """The newest time of the files that a Bazel command or server writes."""
    paths = [
        os.path.join(base, name)
        for name in USED
        if not (ignore_lock and name == "lock")
    ]
    server_dir = os.path.join(base, "server")
    try:
        if stat.S_ISDIR(os.lstat(server_dir).st_mode):
            paths += [entry.path for entry in os.scandir(server_dir)]
    except (FileNotFoundError, NotADirectoryError):
        pass
    times = []
    for path in paths:
        try:
            times.append(os.lstat(path).st_mtime_ns)
        except FileNotFoundError:
            pass
    if times:
        return max(times)
    if fallback_mtime is not None:
        return fallback_mtime
    return os.lstat(base).st_mtime_ns


def server_is_live(base):
    server_dir = os.path.join(base, "server")
    try:
        dir_fd = os.open(
            server_dir, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_NONBLOCK
        )
    except FileNotFoundError:
        return False
    try:
        try:
            pid_fd = os.open(
                "server.pid.txt",
                os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK,
                dir_fd=dir_fd,
            )
        except FileNotFoundError:
            return False
        try:
            if not stat.S_ISREG(os.fstat(pid_fd).st_mode):
                raise OSError(errno.EINVAL, "server.pid.txt is not a regular file")
            pid = os.read(pid_fd, 64).decode("ascii", errors="ignore").strip()
        finally:
            os.close(pid_fd)
    finally:
        os.close(dir_fd)
    return pid.isdigit() and os.path.exists(f"/proc/{pid}")


def take_lock(base, create=False):
    """Takes both kinds of lock. Returns (fd, created) or (None, False)."""
    lock_path = os.path.join(base, "lock")
    created = False
    try:
        fd = os.open(lock_path, os.O_RDWR | os.O_NOFOLLOW | os.O_NONBLOCK)
    except FileNotFoundError:
        if not create:
            return None, False
        fd = os.open(
            lock_path,
            os.O_RDWR | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW | os.O_NONBLOCK,
            0o644,
        )
        created = True
    try:
        if not stat.S_ISREG(os.fstat(fd).st_mode):
            raise OSError(errno.EINVAL, "lock is not a regular file")
        fcntl.lockf(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except OSError:
        os.close(fd)
        raise
    return fd, created


def claim(base, create_lock=False):
    """The reason to keep the output base (or idle), the lock fd, and whether lock was created."""
    try:
        # Do not take the lock of a server in use: a command could want it.
        if server_is_live(base):
            return "live server", None, False
        lock, created = take_lock(base, create=create_lock)
    except (BlockingIOError, PermissionError):
        return "locked", None, False
    except OSError:
        return "lock or server unreadable", None, False
    try:
        # Again: a command that ended before the lock can leave a server.
        state = "live server" if server_is_live(base) else "idle"
    except OSError:
        state = "server unreadable"
    if state != "idle" and lock is not None:
        os.close(lock)
        lock = None
    return state, lock, created


def remove(base, used):
    if not is_output_base(base):
        return "keep (changed)"
    try:
        pre_mtime = os.lstat(base).st_mtime_ns
    except FileNotFoundError:
        return "removed"
    state, _lock, created = claim(base, create_lock=True)  # The lock ends with this process.
    if state != "idle":
        return f"keep ({state})"
    fallback = pre_mtime if created else None
    if last_use(base, ignore_lock=created, fallback_mtime=fallback) != used:
        return "keep (used after the scan)"
    # A read-only directory would stop rm. Only directories: a file can be a
    # hard link to a file in a Bazel cache.
    os.chmod(base, os.lstat(base).st_mode | stat.S_IRWXU)
    for top, names, _ in os.walk(base):
        for name in names:
            inner = os.path.join(top, name)
            if not os.path.islink(inner):
                os.chmod(inner, os.lstat(inner).st_mode | stat.S_IRWXU)
    # README and lock go last, so that the next run finds what is left if this
    # one stops.
    rm = ["rm", "-rf", "--one-file-system", "--"]
    content = [
        os.path.join(base, name)
        for name in os.listdir(base)
        if name not in ("README", "lock")
    ]
    if subprocess.run(rm + content, check=False).returncode == 0:
        subprocess.run(rm + [base], check=False)
    return "failed" if os.path.lexists(base) else "removed"


if sys.argv[1] == "list":
    for name in os.listdir(sys.argv[2]):
        base = os.path.join(sys.argv[2], name)
        if not is_output_base(base):
            continue
        try:
            state, lock, _ = claim(base, create_lock=False)
            if lock is not None:
                os.close(lock)
            print(last_use(base), state, base, sep="\t")
        except OSError as error:
            print(f"  skipped: {base}: {error.strerror}", file=sys.stderr)
else:
    print(remove(sys.argv[2], int(sys.argv[3])))
PY
}

# The caller must own the directory. It must not be a symlink, nor the home
# directory or a directory that holds it.
while [[ "$output_root" == */ ]]; do output_root=${output_root%/}; done
output_real="$(realdir "$output_root" || true)"
if [[ "$output_root" == /* && ! -L "$output_root" && -n "$output_real" && "$output_real" != *$'\n'* ]] &&
	! holds_home "$output_real" && [[ "$(stat -c %u -- "$output_real")" == "$proc_euid" ]]; then
	scan
	bazel_outputs list "$output_real" | sort -n >"$scratch/outputs" ||
		echo "  failed: Bazel output bases $output_real"
	: >"$scratch/idle"
	idle_bytes=0
	while IFS=$'\t' read -r used state dir; do
		reason=$(keep_reason "$dir")
		[[ -n "$reason" || "$state" == idle ]] || reason=$state
		if [[ -n "$reason" ]]; then
			echo "  keep ($reason): $dir"
			continue
		fi
		size=$(du -sxB1 --apparent-size -- "$dir" 2>/dev/null | awk '{ print $1 }' || true)
		size=${size:-0}
		idle_bytes=$((idle_bytes + size))
		printf '%s\t%s\t%s\n' "$used" "$size" "$dir" >>"$scratch/idle"
	done <"$scratch/outputs"
	# Oldest first, as for the Go build cache. Compare seconds so a large
	# --bazel-output-days value cannot overflow 64-bit nanosecond arithmetic.
	cutoff=$(($(date +%s) - bazel_output_days * 86400))
	output_count=0
	output_bytes=0
	while IFS=$'\t' read -r used size dir; do
		used_sec=$((used / 1000000000))
		if ((used_sec >= cutoff && idle_bytes <= bazel_output_max_gib * 1073741824)); then break; fi
		echo "  $dir $(human "$size")"
		output_count=$((output_count + 1))
		output_bytes=$((output_bytes + size))
		if $apply; then
			rescan
			reason=$(keep_reason "$dir")
			if [[ -n "$reason" ]]; then
				echo "  keep ($reason): $dir"
				continue
			fi
			outcome=$(bazel_outputs remove "$dir" "$used") || outcome=failed
			if [[ "$outcome" == removed ]]; then
				idle_bytes=$((idle_bytes - size))
				removed_bytes=$((removed_bytes + size))
			else
				echo "  $outcome: $dir"
			fi
		else
			idle_bytes=$((idle_bytes - size))
		fi
	done <"$scratch/idle"
	echo "Bazel output bases $output_real (idle for $bazel_output_days days, or over $bazel_output_max_gib GiB): $output_count, $(human "$output_bytes")"
	total_bytes=$((total_bytes + output_bytes))
else
	echo "Bazel output bases $output_root: skipped (missing, a symlink, not owned by the caller, or it holds the home directory)"
fi

echo "Reclaimable: $(human "$total_bytes")"
if $apply; then
	echo "Removed: $(human "$removed_bytes")"
	echo "root filesystem after: $(root_usage)"
else
	echo "Dry run. Run with --apply to remove them."
fi
