# usage: each.sh validate|plan. Works on every root module. It has no other verb.
# The state is empty and local, and the sandbox has neither network nor credentials.
#
# A folder that another folder names as a module is planned by its caller. Other folders are
# roots, whatever their name is. A root that cannot be planned is a finding; it also goes to the
# file "skipped", so that a person sees a root that did not work before either.
#
# A root is planned with its own defaults and once more with each file of values that belongs to
# it: *.tfvars beside it, or in a folder below it that holds no program, such as env/prod.tfvars.
export TF_IN_AUTOMATION=1 TF_INPUT=0 CHECKPOINT_DISABLE=1
verb=$1
case $verb in validate | plan) ;; *) exit 3 ;; esac
top=$PWD
out=$PWD/.proofmill-run/out
bad=0
left=0 # whether a root was left out
roots=0

files() { find . -path ./.proofmill-run -prune -o -type f \( -name '*.tf' -o -name '*.tofu' -o -name '*.tf.json' -o -name '*.tofu.json' \) -print; }

broken() { # folder, text
	bad=1
	echo "$1: $2" >> "$out/findings"
	echo "$1: $2" >> "$out/skipped"
}

key() { # path, variant
	printf %s "$1" | sed 's|^\./||; s|^\.$|root|; s|[^A-Za-z0-9._-]|_|g' | cut -c1-100 | tr -d '\n'
	printf %s-%s "$2" "$(printf %s "$1" | cksum | cut -d' ' -f1)"
}

values() { # the files of values of the root in this folder; tofu reads the others by itself
	for v in *.tfvars *.tfvars.json */*.tfvars */*.tfvars.json; do
		case $v in terraform.tfvars* | *.auto.tfvars* | */terraform.tfvars* | */*.auto.tfvars*) continue ;; esac
		[ -f "$v" ] || continue
		case $v in */*) ! ls "${v%/*}"/*.tf "${v%/*}"/*.tofu > /dev/null 2>&1 || continue ;; esac
		printf '%s\n' "$v"
	done
}

one() { # folder, variant
	roots=1
	key=$(key "$1" "$2")
	before=$top/.proofmill-run/base/plan-$key.json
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
		if [ ! -e "$before" ] && grep -qiE 'failed to (query available|resolve) provider|failed to install provider' /tmp/log; then
			left=1 # a new root, or one that never had a plan here; the image can get the provider
			echo "$1: the image lacks a provider, so there is no plan" >> "$out/skipped"
		else
			broken "$1" "init failed, often because the image lacks a provider"
		fi
	elif [ "$verb" = validate ]; then
		tofu validate -no-color || broken "$1" "not valid"
	elif tofu plan -no-color -lock=false -out="/tmp/plan-$key" > /tmp/log 2>&1; then
		cat /tmp/log
		tofu show -json "/tmp/plan-$key" > "$out/plan-$key.json" || broken "$1" "the plan cannot be read"
		others "$1" "$2"
	else
		cat /tmp/log
		if grep -q 'No value for required variable' /tmp/log; then
			[ -n "$(values)" ] && [ ! -e "$before" ] || echo "$1: a required variable has no value, so there is no plan" >> "$out/skipped"
			echo '{}' > "$out/unplanned-$key.json"
			others "$1" "$2"
		else
			broken "$1" "the plan failed"
		fi
	fi
	grep -oE '"Dir": *"[^"]*"' "$TF_DATA_DIR/modules/modules.json" 2> /dev/null | sed 's/^"Dir": *"//; s/"$//' |
		while IFS= read -r m; do (cd "$m" 2> /dev/null && pwd) >> /tmp/loaded; done
	rm -f proofmill_override.tf
	cd "$top" || exit 3
}

others() { # folder, variant: the same root with each file of values
	values > /tmp/values
	while IFS= read -r v; do
		echo "== $1 with $v"
		k=$(key "$1/$v" "$2")
		if tofu plan -no-color -lock=false -var-file="$v" -out="/tmp/plan-$k" > /tmp/log 2>&1 < /dev/null; then
			tofu show -json "/tmp/plan-$k" > "$out/plan-$k.json" || broken "$1/$v" "the plan cannot be read"
		elif [ -e "$top/.proofmill-run/base/plan-$k.json" ]; then
			cat /tmp/log
			broken "$1/$v" "the plan failed"
		else
			cat /tmp/log
			echo "$1/$v: there is no plan with these values" >> "$out/skipped"
		fi
	done < /tmp/values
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
[ "$verb" = plan ] || { [ $left = 1 ] || [ $roots = 0 ] || echo "every root checked"; exit $bad; }
