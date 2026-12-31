#!/bin/sh
# Joins the files of changelog.d/ into [Unreleased] of CHANGELOG.md and removes them. Run it at a release.
#   scripts/changelog.sh [root folder]
# Each entry goes to the end of its category, in the order of the file names. Without an entry it does
# nothing. When a file cannot be used it changes nothing and fails. changelog.d/README.md says how to write one.
set -eu
cd "${1:-$(dirname "$0")/..}"
export LC_ALL=C # the same order of the names on every machine
set --
for file in ./changelog.d/*; do
  case $file in
    ./changelog.d/README.md | './changelog.d/*') continue ;;
    ./changelog.d/?*.added.md | ./changelog.d/?*.changed.md | ./changelog.d/?*.deprecated.md) ;;
    ./changelog.d/?*.removed.md | ./changelog.d/?*.fixed.md | ./changelog.d/?*.security.md) ;;
    *) echo "$file: the name must end with .added.md, .changed.md, .deprecated.md, .removed.md, .fixed.md or .security.md" >&2; exit 1 ;;
  esac
  grep -q '[^[:space:]]' "$file" || { echo "$file has no text" >&2; exit 1; }
  set -- "$@" "$file"
done
[ $# -gt 0 ] || exit 0
trap 'rm -f CHANGELOG.md.tmp' EXIT
awk '
function fail(why) { print why > "/dev/stderr"; exit 1 }
# put prints a line of [Unreleased]. Blank lines wait, so that none is left at the end of a category.
function put(line) {
  if (line ~ /^[ \t\r]*$/) { blank++; return }
  for (; blank > 0; blank--) print ""
  print line
}
function entries(c) {
  if (c in new) printf "%s", new[c]
  delete new[c]
}
# missing makes the categories that have entries and no heading, up to the one with this number.
function missing(before,  c) {
  for (c = 1; c < before; c++) if ((c in new) && !(c in there)) {
    print "\n### " name[c] "\n"
    entries(c)
  }
}
# finish ends the category that is open.
function finish() {
  if (open && (open in new)) {
    if (bare) print ""
    entries(open)
  }
  open = blank = 0
}
BEGIN {
  count = split("Added Changed Deprecated Removed Fixed Security", name, " ")
  for (c = 1; c <= count; c++) number[tolower(name[c])] = c
  for (i = 1; i < ARGC; i++) {
    parts = split(ARGV[i], part, ".")
    c = number[part[parts - 1]]
    text = gap = ""
    while ((got = (getline line < ARGV[i])) > 0) {
      sub(/\r$/, "", line)
      if (line ~ /^[ \t]*$/) { if (text != "") gap = gap "\n"; continue }
      text = text gap line "\n"
      gap = ""
    }
    if (got < 0) fail("cannot read " ARGV[i])
    close(ARGV[i])
    new[c] = new[c] text
  }
  while ((got = (getline line < "CHANGELOG.md")) > 0) all[++lines] = line
  if (got < 0) fail("cannot read CHANGELOG.md")
  for (i = 1; i <= lines && !start; i++) if (all[i] ~ /^## \[Unreleased\]/) start = i
  if (!start) fail("CHANGELOG.md has no heading ## [Unreleased]")
  # It ends at the next release, or at the links below the last one.
  for (end = start + 1; end <= lines && all[end] !~ /^## / && all[end] !~ /^\[[^]]+\]: /; end++) {
    if (all[end] ~ /^### /) there[kind(all[end])] = 1
  }
  for (i = 1; i <= start; i++) print all[i]
  for (i = start + 1; i < end; i++) {
    if (all[i] ~ /^### /) {
      finish()
      c = kind(all[i])
      if (c) missing(c)
      print "\n" all[i]
      open = c
      bare = 1
      continue
    }
    if (all[i] !~ /^[ \t\r]*$/) bare = 0
    put(all[i])
  }
  finish()
  missing(count + 1)
  if (end <= lines) print ""
  for (i = end; i <= lines; i++) print all[i]
}
function kind(line) {
  sub(/^### +/, "", line)
  sub(/[ \t\r]+$/, "", line)
  return number[tolower(line)] + 0
}
' "$@" >CHANGELOG.md.tmp
mv CHANGELOG.md.tmp CHANGELOG.md
rm -- "$@"
