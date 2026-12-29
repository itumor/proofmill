package manifests

import rego.v1

# With --combine the input is a list of {path, contents}. Every object counts, wherever it is:
# in one of several documents or in a List. One chart can be rendered with several values files,
# and what one environment loses is lost, whatever the others keep.
objects(part) := {[render, id, d] |
	some f in input
	contains(f.path, part)
	render := regex.replace(f.path, `^.*/`, "")
	walk(f.contents, [_, d])
	is_string(d.kind)
	is_object(d.metadata)
	not endswith(d.kind, "List")
	id := sprintf("%v/%v", [d.kind, object.get(d.metadata, "name", "?")])
}

key(file) := regex.replace(file, `^.*/|-[0-9]+\.yaml$`, "")

charts(part) := {key(f.path) |
	some f in input
	contains(f.path, part)
}

all_new := objects("/out/")

new contains [id, d] if some [_, id, d] in all_new

old := objects("/base/")

keeps_data := {"PersistentVolumeClaim", "PersistentVolume", "StatefulSet", "Namespace", "CustomResourceDefinition"}

# The approved plan can name what goes away: class data_deletion and Kind/name in its scope.
approved contains word if {
	some f in input
	endswith(f.path, "/approved.json")
	f.contents.risk_class == "data_deletion"
	some word in split(regex.replace(f.contents.scope, "[\\s`,;]+", " "), " ")
}

renders := {regex.replace(f.path, `^.*/`, "") |
	some f in input
	contains(f.path, "/out/")
}

kept := {[render, id] | some [render, id, _] in all_new}

still(render, id, _) if [render, id] in kept

# A file of values went away, and the chart is still there with the object.
still(render, id, _) if {
	not render in renders
	some [other, id2] in kept
	id2 == id
	key(other) == key(render)
}

# A chart that moved as a whole keeps its objects: the same ones are now in one that the base did not have.
still(render, id, d) if {
	not key(render) in charts("/out/")
	some [other, id2, d2] in all_new
	id2 == id
	d2 == d
	not key(other) in charts("/base/")
}

deny contains msg if {
	some [render, id, d] in old
	d.kind in keeps_data
	not still(render, id, d)
	not id in approved
	msg := sprintf("%s is gone after the change, so its data would be deleted. If that is wanted, a plan of class data_deletion names it in its scope", [id])
}

pod(d) := d.spec if d.kind == "Pod"

pod(d) := d.spec.jobTemplate.spec.template.spec if d.kind == "CronJob"

pod(d) := d.spec.template.spec if d.kind in {"Deployment", "StatefulSet", "DaemonSet", "ReplicaSet", "Job"}

containers(d) := array.concat(object.get(pod(d), "containers", []), object.get(pod(d), "initContainers", []))

deny contains msg if {
	some [id, d] in new
	some c in containers(d)
	c.securityContext.privileged == true
	msg := sprintf("%s: container %s is privileged", [id, c.name])
}

deny contains msg if {
	some [id, d] in new
	some c in containers(d)
	not pinned(c.image)
	msg := sprintf("%s: image %s has no fixed version", [id, c.image])
}

pinned(image) if contains(image, "@sha256:")

pinned(image) if {
	tag := regex.find_n(`:[^:/]+$`, image, 1)[0]
	tag != ":latest"
}

deny contains msg if {
	some [id, d] in new
	some c in containers(d)
	not c.resources.limits.memory
	msg := sprintf("%s: container %s has no memory limit", [id, c.name])
}

deny contains msg if {
	some [id, d] in new
	some key in ["hostNetwork", "hostPID", "hostIPC"]
	pod(d)[key] == true
	msg := sprintf("%s: %s is on", [id, key])
}

deny contains msg if {
	some [id, d] in new
	some v in pod(d).volumes
	v.hostPath
	msg := sprintf("%s: volume %s is a folder of the node", [id, v.name])
}

deny contains msg if {
	some [id, d] in new
	d.kind in {"ClusterRole", "Role"}
	some r in d.rules
	"*" in r.verbs
	"*" in r.resources
	msg := sprintf("%s allows everything", [id])
}

deny contains msg if {
	some [id, d] in new
	d.kind in {"ClusterRoleBinding", "RoleBinding"}
	d.roleRef.name == "cluster-admin"
	msg := sprintf("%s gives cluster-admin", [id])
}
