# Checks the syntax of every playbook, wherever it is. No host is contacted: there is no network
# and no inventory. A playbook runs from the folder with its ansible.cfg, as people run it.
# A module of a collection that the image lacks cannot be checked here; ansible-lint reports it.
export ANSIBLE_LOCAL_TEMP=/tmp/a ANSIBLE_HOME=/tmp/ah ANSIBLE_NOCOLOR=1
top=$PWD
bad=0
good=0
find . \( -name .proofmill-run -o -name .git -o -name molecule -o -name collections \) -prune -o -type f \( -name '*.yml' -o -name '*.yaml' \) -print | sort > /tmp/files

playbook() { # a list of plays, not an inventory or an object of Kubernetes
	awk '/^(---.*|[[:space:]]*(#.*)?)$/ { next } { exit !/^- / }' "$1" && grep -qE '^(- +|  )(hosts|import_playbook|ansible\.builtin\.import_playbook):' "$1"
}

while IFS= read -r f; do
	playbook "$f" || continue
	d=${f%/*}
	while [ "$d" != . ] && [ ! -e "$d/ansible.cfg" ]; do
		case $d in */*) d=${d%/*} ;; *) d=. ;; esac
	done
	if (cd "$d" && ansible-playbook --syntax-check -i localhost, "./${f#"$d"/}") < /dev/null > /tmp/log 2>&1; then
		good=1
	elif grep -q "couldn't resolve module/action" /tmp/log && ! grep -qE "module/action '(ansible\.(builtin|legacy)\.|[^.']*')" /tmp/log; then
		echo "not checked, a collection is missing: $f"
	else
		bad=1
	fi
	cat /tmp/log
	cd "$top" || exit 3
done < /tmp/files
[ $good = 0 ] || echo "playbooks checked"
exit $bad
