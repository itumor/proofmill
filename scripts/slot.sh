#!/bin/bash
# Runs a heavy test when there is room for it: scripts/slot.sh docker CMD..., or scripts/slot.sh big CMD...
# Two "docker" tests may run at a time, and one "big" one (a kind cluster or GitLab). All worktrees
# of this machine share the slots. The first "docker" test needs 3 GB of free disk, a second one
# and a "big" one need 6 GB, because each new container also costs memory, and so swap.
# macOS only (lockf). The exit code is the one of CMD.
set -u
kind=${1:?docker or big}; shift
dir=/tmp/proofmill-slots; mkdir -p "$dir"
case $kind in docker) slots="docker1 docker2" ;; big) slots=big ;; *) echo "docker or big" >&2; exit 2 ;; esac
said=
while :; do
  free=$(df -g /System/Volumes/Data | awk 'NR==2 {print $4}')
  for s in $slots; do
    need=6; [ $s = docker1 ] && need=3
    if [ "$free" -ge $need ]; then
      mark=$(mktemp "$dir/ran.XXXXXX"); rm -f "$mark"
      lockf -k -s -t 0 "$dir/$s" /bin/bash -c 'touch "$0"; exec "$@"' "$mark" "$@"; code=$?
      if [ -e "$mark" ]; then rm -f "$mark"; exit $code; fi
    fi
  done
  [ -n "$said" ] || echo "slot.sh: waiting for a $kind slot (${free} GB free)" >&2; said=1
  sleep 5
done
