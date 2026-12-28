package terraform

import rego.v1

# With --combine the input is a list of {path, contents}. "base" is the plan before the change.
new_plans contains f.contents if {
	some f in input
	contains(f.path, "/out/")
}

old_plans contains f.contents if {
	some f in input
	contains(f.path, "/base/")
}

planned(plans) := {r.address: r |
	some p in plans
	some r in p.resource_changes
	r.mode == "managed"
	some a in r.change.actions
	a != "delete"
}

new := planned(new_plans)

old := planned(old_plans)

deny contains msg if {
	some address, _ in old
	not new[address]
	msg := sprintf("%s is in the plan of the base and gone after the change, so it would be deleted", [address])
}

deny contains msg if {
	some address, r in new
	some path, value
	walk(r.change.after, [path, value])
	value in {"0.0.0.0/0", "::/0"}
	some key in path
	key in {"ingress", "cidr_blocks", "cidr_ipv4", "cidr_ipv6", "source_ranges", "source_address_prefix", "ipv6_cidr_blocks"}
	not egress(r, path)
	msg := sprintf("%s is open to every address", [address])
}

egress(_, path) if "egress" in path

egress(r, _) if r.change.after.type == "egress"

egress(r, _) if endswith(r.type, "_egress_rule")

egress(r, _) if startswith(r.type, "aws_route")

deny contains msg if {
	some address, r in new
	r.change.after.acl in {"public-read", "public-read-write", "website"}
	msg := sprintf("%s is a public bucket", [address])
}

deny contains msg if {
	some address, r in new
	r.change.after.publicly_accessible == true
	msg := sprintf("%s is a database on the public network", [address])
}

deny contains msg if {
	some address, r in new
	some key in ["policy", "assume_role_policy"]
	doc := json.unmarshal(r.change.after[key])
	some s in as_list(doc.Statement)
	s.Effect == "Allow"
	"*" in as_list(s.Action)
	"*" in as_list(s.Resource)
	msg := sprintf("%s allows every action on every resource", [address])
}

as_list(x) := x if is_array(x)

as_list(x) := [x] if not is_array(x)
