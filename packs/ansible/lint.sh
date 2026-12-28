# Findings of ansible-lint for the whole repo, without line numbers.
export ANSIBLE_LOCAL_TEMP=/tmp/a ANSIBLE_HOME=/tmp/ah XDG_CACHE_HOME=/tmp/c
ansible-lint --offline --nocolor -q -f pep8 --profile basic > /tmp/r 2> /tmp/err
rc=$?
[ $rc = 0 ] || [ $rc = 2 ] || { cat /tmp/err /tmp/r; exit 3; }
[ $rc = 0 ] || [ -s /tmp/r ] || { cat /tmp/err; exit 3; }
sed -E 's/^([^:]+):[0-9]+(:[0-9]+)?:/\1:/' /tmp/r > .proofmill-run/out/findings
# A comment or a tag in the change must not switch the check off.
find . -path ./.proofmill-run -prune -o -path ./.git -prune -o -type f \( -name '*.yml' -o -name '*.yaml' \) -exec grep -HoE '# *noqa.*|skip_ansible_lint' {} + |
	sed -E 's|^\./([^:]*):|\1: ansible-lint is switched off here: |' >> .proofmill-run/out/findings
exit 0
