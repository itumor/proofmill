#!/bin/sh
# Starts a small forge (Gitea, MIT) on this machine with one repo and two tickets. Use it like this:
#   eval "$(sh examples/quickstart/start.sh)"
# It prints two lines for the shell: DEMO, a new temporary folder with factory.yaml, and the token of
# the forge. Run it again to start from the beginning. stop.sh removes the forge.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
port=${PROOFMILL_QUICKSTART_PORT:-3080}
name=proofmill-quickstart
url=http://127.0.0.1:$port
say() { echo "$@" >&2; }

for need in docker curl base64; do
  command -v "$need" >/dev/null || { say "$need is missing"; exit 1; }
done
docker version --format '{{.Server.Version}}' >/dev/null || { say "Docker does not answer"; exit 1; }

sh "$here/stop.sh"
say "getting three images: the forge, the system for the workers and gitleaks, which looks at everything before it is sent"
gitleaks=$(sed -n 's/^gitleaks: *//p' "$here/../../packs/images.yaml")
for image in alpine:3.25 "$gitleaks"; do
  docker image inspect "$image" >/dev/null 2>&1 || docker pull -q "$image" >/dev/null
done
docker run -d --name $name --label proofmill.demo=1 -p "127.0.0.1:$port:3000" \
  -e GITEA__security__INSTALL_LOCK=true -e GITEA__database__DB_TYPE=sqlite3 \
  -e "GITEA__server__ROOT_URL=$url/" -e GITEA__server__OFFLINE_MODE=true \
  -e GITEA__service__DISABLE_REGISTRATION=true gitea/gitea:1.24-rootless >/dev/null

say "waiting for the forge"
tries=0
until curl -fs "$url/api/v1/version" >/dev/null 2>&1; do
  tries=$((tries + 1))
  [ $tries -lt 90 ] || { docker logs --tail 20 $name >&2; say "the forge did not start"; exit 1; }
  sleep 1
done

password=$(od -An -tx1 -N12 /dev/urandom | tr -d ' \n')
docker exec $name gitea admin user create --admin --username factory --password "$password" \
  --email factory@example.com --must-change-password=false >/dev/null
token=$(docker exec $name gitea admin user generate-access-token --username factory --scopes all --raw)

api() { # api <path> <json>
  curl -fsS -H "Authorization: token $token" -H 'Content-Type: application/json' "$url/api/v1$1" -d "$2"
}
add() { # add <file> <text for printf>
  # shellcheck disable=SC2059
  text="{\"message\":\"Add $1\",\"content\":\"$(printf "$2" | base64 | tr -d '\n')\"}"
  api "/repos/factory/shop/contents/$1" "$text" >/dev/null
}
api /user/repos '{"name":"shop","auto_init":true,"default_branch":"main"}' >/dev/null
add times.sh '#!/bin/sh\n# Prints the product of two numbers.\necho $(($1 + $2))\n'
add test.sh '#!/bin/sh\n[ "$(sh times.sh 3 4)" = 12 ]\n'
label=$(api /repos/factory/shop/labels '{"name":"factory","color":"#1f6feb"}' | sed 's/^{"id":\([0-9]*\).*/\1/')
api /repos/factory/shop/labels '{"name":"proofmill-review","color":"#8250df"}' >/dev/null
api /repos/factory/shop/labels '{"name":"proofmill-done","color":"#1a7f37"}' >/dev/null

plan='proofmill-plan:\n  scope: Multiply instead of add\n  files: [times.sh]\n  risk_class: code\n  acceptance_checks:\n    - { name: unit test, command: sh test.sh }\n  expected_result: sh test.sh passes\n'
issue() { # issue <title> <first sentence>
  text="{\"title\":\"$1\",\"labels\":[$label],\"body\":\"$2\\n\\n$plan\"}"
  api /repos/factory/shop/issues "$text" >/dev/null
}
issue '3 times 4 gives 7' 'It should give 12.'
issue 'A worker that goes too far' 'The sample worker changes the test for this ticket too, and the plan does not allow it.'

demo=$(mktemp -d)
sed "s|FORGE_URL|$url|" "$here/factory.template.yaml" >"$demo/factory.yaml"
say "ready: $url/factory/shop/issues"
say "to look around, log in as factory with the password $password"
echo "DEMO=$demo"
echo "export PROOFMILL_QUICKSTART_TOKEN=$token"
