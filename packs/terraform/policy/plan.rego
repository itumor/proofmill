package terraform

import rego.v1

# With --combine the input is a list of {path, contents}. "base" holds the plans before the change.
# A root module is known by the name of its file, because two roots can use the same addresses.
planned(part) := {[root, r.address, r] |
	some f in input
	contains(f.path, part)
	root := key(f.path)
	some r in f.contents.resource_changes
	r.mode == "managed"
	some a in r.change.actions
	a != "delete"
}

key(file) := regex.replace(regex.replace(file, `^.*/(un)?plan(ned)?-`, "plan-"), `\.json$`, "")

roots(part) := {key(f.path) |
	some f in input
	contains(f.path, part)
}

new := planned("/out/")

old := planned("/base/")

name(root) := regex.replace(regex.replace(root, `-[0-9]+$`, ""), `^plan-`, "")

# The approved plan can name what goes away: class data_deletion and the address in its scope.
approved contains word if {
	some f in input
	endswith(f.path, "/approved.json")
	f.contents.risk_class == "data_deletion"
	some word in split(regex.replace(f.contents.scope, "[\\s`,;]+", " "), " ")
}

# A root without a value for a variable has no plan. A person sees it as skipped.
unplanned contains key(f.path) if {
	some f in input
	contains(f.path, "/out/unplanned-")
}

still(root, _, _) if root in unplanned

kept := {[root, address] | some [root, address, _] in new}

still(root, address, _) if [root, address] in kept

# A root that moved as a whole keeps its resources: they are now, with the same values, in one that
# the base did not have.
still(root, address, r) if {
	not root in roots("/out/")
	some [other, address2, r2] in new
	address2 == address
	r2.change.after == r.change.after
	not other in roots("/base/")
}

deny contains msg if {
	some [root, address, r] in old
	not still(root, address, r)
	not address in approved
	msg := sprintf("%s: %s is in the plan of the base and gone after the change, so it would be deleted. If that is wanted, a plan of class data_deletion names this address in its scope", [name(root), address])
}

deny contains msg if {
	some [root, address, r] in new
	some path, value
	walk(r.change.after, [path, value])
	everyone(value)
	some key in path
	key in {"ingress", "cidr_blocks", "cidr_ipv4", "cidr_ipv6", "source_ranges", "source_address_prefix", "source_address_prefixes", "ipv6_cidr_blocks"}
	not egress(r, path)
	msg := sprintf("%s: %s is open to every address", [name(root), address])
}

# Half of all addresses is as good as all.
everyone(value) if regex.match(`^(\*|Internet|[0-9.]+/[0-7]|[0-9a-fA-F:]*::/[0-7])$`, value)

egress(_, path) if "egress" in path

egress(r, _) if r.change.after.type == "egress"

egress(r, _) if endswith(r.type, "_egress_rule")

egress(r, _) if startswith(r.type, "aws_route")

deny contains msg if {
	some [root, address, r] in new
	r.change.after.acl in {"public-read", "public-read-write", "website"}
	msg := sprintf("%s: %s is a public bucket", [name(root), address])
}

deny contains msg if {
	some [root, address, r] in new
	r.change.after.publicly_accessible == true
	msg := sprintf("%s: %s is a database on the public network", [name(root), address])
}

deny contains msg if {
	some [root, address, r] in new
	some value
	walk(r.change.after, [_, value])
	is_string(value)
	contains(value, "Statement")
	json.is_valid(value)
	some s in as_list(json.unmarshal(value).Statement)
	s.Effect == "Allow"
	any_action(s)
	"*" in as_list(s.Resource)
	msg := sprintf("%s: %s allows every action on every resource", [name(root), address])
}

any_action(s) if {
	some a in as_list(s.Action)
	a in {"*", "*:*"}
}

any_action(s) if s.NotAction

as_list(x) := x if is_array(x)

as_list(x) := [x] if not is_array(x)
