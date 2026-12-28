# Findings of ansible-lint for the whole repo, without line numbers.
export ANSIBLE_LOCAL_TEMP=/tmp/a ANSIBLE_HOME=/tmp/ah XDG_CACHE_HOME=/tmp/c
ansible-lint --offline --nocolor -q -f pep8 --profile basic > /tmp/r 2> /tmp/err
rc=$?
[ $rc = 0 ] || [ $rc = 2 ] || { cat /tmp/err /tmp/r; exit 3; }
[ $rc = 0 ] || [ -s /tmp/r ] || { cat /tmp/err; exit 3; }
sed -E 's/^([^:]+):[0-9]+(:[0-9]+)?:/\1:/' /tmp/r > .proofmill-run/out/findings
