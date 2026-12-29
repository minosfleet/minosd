//go:build manage

package talosaccess

// The manage build signs for the observe group and the manage group.
var wantGroups = []string{"minosd:observe", "minosd:manage"}
