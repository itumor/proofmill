# usage: each.sh validate|plan. Works on every root module. It has no other verb.
# The state is empty and local, and the sandbox has neither network nor credentials.
#
# A folder that another folder names as a module is planned by its caller. Other folders are
# roots, whatever their name is. A root that cannot be planned is a finding; it also goes to the
# file "skipped", so that a person sees a root that did not work before either.
export TF_IN_AUTOMATION=1 TF_INPUT=0 CHECKPOINT_DISABLE=1
verb=$1
case $verb in validate | plan) ;; *) exit 3 ;; esac
top=$PWD
out=$PWD/.proofmill-run/out
bad=0

files() { find . -path ./.proofmill-run -prune -o -type f \( -name '*.tf' -o -name '*.tofu' -o -name '*.tf.json' -o -name '*.tofu.json' \) -print; }

broken() { # folder, text
	bad=1
	echo "$1: $2" >> "$out/findings"
	echo "$1: $2" >> "$out/skipped"
}

one() { # folder, variant
	key=$(printf %s "$1" | sed 's|^\./||; s|^\.$|root|; s|[^A-Za-z0-9._-]|_|g' | cut -c1-100)$2-$(printf %s "$1" | cksum | cut -d' ' -f1)
	echo "== $1"
	cd "$1" || { broken "$1" "cannot be opened"; return; }
	if [ -e proofmill_override.tf ]; then
		broken "$1" "the file name proofmill_override.tf is reserved"
		cd "$top"
		return
	fi
	export TF_DATA_DIR=/tmp/tf-data-$key
	printf 'terraform {\n  backend "local" {}\n}\n' > proofmill_override.tf
	if ! { tofu init -no-color -lockfile=readonly || tofu init -no-color; } > /tmp/log 2>&1; then
		cat /tmp/log
		broken "$1" "init failed, often because the image lacks a provider"
	elif [ "$verb" = validate ]; then
		tofu validate -no-color || broken "$1" "not valid"
	elif tofu plan -no-color -lock=false -out="/tmp/plan-$key" > /tmp/log 2>&1; then
		cat /tmp/log
		tofu show -json "/tmp/plan-$key" > "$out/plan-$key.json" || broken "$1" "the plan cannot be read"
	else
		cat /tmp/log
		if grep -q 'No value for required variable' /tmp/log; then
			echo "$1: a required variable has no value, so there is no plan" >> "$out/skipped"
			echo '{}' > "$out/unplanned-$key.json"
		else
			broken "$1" "the plan failed"
		fi
	fi
	grep -oE '"Dir": *"[^"]*"' "$TF_DATA_DIR/modules/modules.json" 2> /dev/null | sed 's/^"Dir": *"//; s/"$//' |
		while IFS= read -r m; do (cd "$m" 2> /dev/null && pwd) >> /tmp/loaded; done
	rm -f proofmill_override.tf
	cd "$top" || exit 3
}

every() { # variant
	files | sed 's|/[^/]*$||' | sort -u > /tmp/folders
	: > /tmp/called
	: > /tmp/loaded
	while IFS= read -r d; do
		cat "$d"/*.tf "$d"/*.tofu "$d"/*.json 2> /dev/null | grep -oE 'source"?[[:space:]]*[=:][[:space:]]*"\.\.?/[^"]*"' | sed 's/"$//; s/.*"//' |
			while IFS= read -r m; do (cd "$d/$m" 2> /dev/null && pwd) >> /tmp/called; done
	done < /tmp/folders
	while IFS= read -r d; do
		grep -qxF "$(cd "$d" && pwd)" /tmp/called || one "$d" "$1" < /dev/null
	done < /tmp/folders
	while IFS= read -r d; do # named as a module, but no root loads it
		p=$(cd "$d" && pwd)
		! grep -qxF "$p" /tmp/called || grep -qxF "$p" /tmp/loaded || one "$d" "$1" < /dev/null
	done < /tmp/folders
}

every ""
# OpenTofu reads x.tofu in place of x.tf, Terraform does not. With both, both count.
files | grep -E '\.tofu(\.json)?$' > /tmp/tofu
twice=
while IFS= read -r f; do
	t=$(printf %s "$f" | sed -E 's/\.tofu(\.json)?$/.tf\1/')
	[ ! -e "$t" ] || { rm "$f"; twice=1; }
done < /tmp/tofu
[ -z "$twice" ] || every -tf
[ "$verb" = plan ] || exit $bad
