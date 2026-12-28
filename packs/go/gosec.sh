# Findings of gosec without line numbers. A changed file that a build constraint leaves out on
# Linux is scanned with the tags and systems that take it in. If none does, it goes to "skipped".
# Four rules are left out, because correct code breaks them every day: a file whose path is a
# variable (G304), and files and folders that others may read (G301, G302, G306).
export GOTOOLCHAIN=local GOPROXY=off GOFLAGS=-buildvcs=false CGO_ENABLED=0
findings=.proofmill-run/out/findings

scan() { # further arguments go to gosec
	rm -f /tmp/r
	gosec -nosec -exclude=G301,G302,G304,G306 -quiet -no-fail -severity medium -confidence medium -fmt golint "$@" -out /tmp/r ./... || exit 3
	[ ! -s /tmp/r ] || sed -E 's|^/work/src/||; s/:[0-9]+:[0-9]+:/:/' /tmp/r
}

# Lines of the second file that are in the first one, or are not. (grep -f differs between systems
# when the first file is empty.)
in_first() { awk 'FILENAME == ARGV[1] { first[$0]; next } $0 in first' "$1" "$2"; }
not_in_first() { awk 'FILENAME == ARGV[1] { first[$0]; next } !($0 in first)' "$1" "$2"; }

left_out() { # changed files that no package has with these arguments
	go list -e -f '{{$d := .Dir}}{{range .IgnoredGoFiles}}{{$d}}/{{.}}{{"\n"}}{{end}}' "$@" ./... | sed 's|^/work/src/|./|' | sort -u > /tmp/ignored
	tr '\0' '\n' < .proofmill-run/files0 > /tmp/changed
	in_first /tmp/ignored /tmp/changed
}

scan > "$findings" || exit 3
left_out > /tmp/left
words=$(tr '\n' '\0' < /tmp/left | xargs -0 grep -hE '^//go:build |^// *\+build ' | sed -E 's#^// *(go:build|[+]build)##' | grep -oE '!?[A-Za-z_][A-Za-z0-9_.]*' | grep -vE '^!|^(linux|windows|darwin|ignore)$' | sort -u | paste -sd, -)
for system in linux windows darwin; do
	[ -s /tmp/left ] || break
	export GOOS=$system
	left_out -tags "$words" > /tmp/after
	not_in_first /tmp/after /tmp/left | sed 's|^\./||' > /tmp/now # files that this round takes in
	if [ -s /tmp/now ]; then
		scan -tags "$words" > /tmp/more || exit 3
		awk -F: 'NR == FNR { want[$0]; next } $1 in want' /tmp/now /tmp/more >> "$findings"
	fi
	in_first /tmp/after /tmp/left > /tmp/rest
	mv /tmp/rest /tmp/left
done
unset GOOS
sed 's|^\./||; s/$/: no build that was tried has this file/' /tmp/left > .proofmill-run/out/skipped
exit 0
