//go:build manage

package talosaccess

// groupManage is the group bound to the manage mode's rights. It exists in
// the manage build only.
const groupManage = "minosd:manage"

// kubeGroups are the groups of the manage build's certificate: the observe
// group and the manage group.
func kubeGroups() []string { return []string{groupObserve, groupManage} }
