# Checks the syntax of every playbook. No host is contacted: there is no network and no inventory.
export ANSIBLE_LOCAL_TEMP=/tmp/a ANSIBLE_HOME=/tmp/ah ANSIBLE_NOCOLOR=1
for f in *.yml *.yaml playbooks/*.yml playbooks/*.yaml; do
	[ -f "$f" ] && grep -qE '^- *(hosts|name|import_playbook|ansible\.builtin\.import_playbook):' "$f" && grep -qE '^ *-? *(hosts|import_playbook|ansible\.builtin\.import_playbook):' "$f" || continue
	ansible-playbook --syntax-check -i localhost, "./$f" || exit 1
done
