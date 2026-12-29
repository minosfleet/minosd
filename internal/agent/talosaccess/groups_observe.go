//go:build !manage

package talosaccess

// kubeGroups are the groups of the observe build's certificate. The manage
// group is not written in this build's files: it cannot be asked for.
func kubeGroups() []string { return []string{groupObserve} }
