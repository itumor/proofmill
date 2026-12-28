# usage: each.sh validate|plan. Works on every folder that holds a root module. It has no other verb.
# The state is empty and local, and the sandbox has neither network nor credentials.
export TF_IN_AUTOMATION=1 TF_INPUT=0 CHECKPOINT_DISABLE=1 TF_DATA_DIR=/tmp/tf-data
run=$PWD/.proofmill-run
find . -name .proofmill-run -prune -o -name '*.tf' -type f -print | sed 's|/[^/]*$||' | sort -u > /tmp/folders
[ -s /tmp/folders ] || exit 0
n=0
while IFS= read -r d; do
	case $d in */modules/*) continue ;; esac # a module is planned by the root that calls it
	n=$((n + 1))
	(
		cd "$d" || exit 3
		printf 'terraform {\n  backend "local" {}\n}\n' > proofmill_override.tf
		export TF_DATA_DIR=/tmp/tf-data-$n
		echo "== $d"
		tofu init -no-color -lockfile=readonly > /tmp/init 2>&1 || tofu init -no-color > /tmp/init 2>&1 || { cat /tmp/init; exit 3; }
		case $1 in
		validate) tofu validate -no-color ;;
		plan)
			tofu plan -no-color -lock=false -out=/tmp/plan-$n || exit 3
			tofu show -json /tmp/plan-$n > "$run/out/plan-$n.json" || exit 3
			;;
		*) exit 3 ;;
		esac
	) < /dev/null || exit 1
done < /tmp/folders
