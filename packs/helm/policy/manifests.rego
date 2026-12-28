package manifests

import rego.v1

# With --combine the input is a list of {path, contents}. A file with several documents is a list.
docs(part) := {id: d |
	some f in input
	contains(f.path, part)
	some d in as_list(f.contents)
	is_object(d)
	id := sprintf("%v/%v", [d.kind, object.get(d, ["metadata", "name"], "?")])
}

new := docs("/out/")

old := docs("/base/")

as_list(x) := x if is_array(x)

as_list(x) := [x] if not is_array(x)

keeps_data := {"PersistentVolumeClaim", "PersistentVolume", "StatefulSet", "Namespace", "CustomResourceDefinition"}

deny contains msg if {
	some id, d in old
	d.kind in keeps_data
	not new[id]
	msg := sprintf("%s is gone after the change, so its data would be deleted", [id])
}

pod(d) := d.spec if d.kind == "Pod"

pod(d) := d.spec.jobTemplate.spec.template.spec if d.kind == "CronJob"

pod(d) := d.spec.template.spec if d.kind in {"Deployment", "StatefulSet", "DaemonSet", "ReplicaSet", "Job"}

containers(d) := array.concat(object.get(pod(d), "containers", []), object.get(pod(d), "initContainers", []))

deny contains msg if {
	some id, d in new
	some c in containers(d)
	c.securityContext.privileged == true
	msg := sprintf("%s: container %s is privileged", [id, c.name])
}

deny contains msg if {
	some id, d in new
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
	some id, d in new
	some c in containers(d)
	not c.resources.limits.memory
	msg := sprintf("%s: container %s has no memory limit", [id, c.name])
}

deny contains msg if {
	some id, d in new
	some key in ["hostNetwork", "hostPID", "hostIPC"]
	pod(d)[key] == true
	msg := sprintf("%s: %s is on", [id, key])
}

deny contains msg if {
	some id, d in new
	some v in pod(d).volumes
	v.hostPath
	msg := sprintf("%s: volume %s is a folder of the node", [id, v.name])
}

deny contains msg if {
	some id, d in new
	d.kind in {"ClusterRole", "Role"}
	some r in d.rules
	"*" in r.verbs
	"*" in r.resources
	msg := sprintf("%s allows everything", [id])
}

deny contains msg if {
	some id, d in new
	d.kind in {"ClusterRoleBinding", "RoleBinding"}
	d.roleRef.name == "cluster-admin"
	msg := sprintf("%s gives cluster-admin", [id])
}
