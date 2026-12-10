//go:build !linux

package networks

// deleteLink has nothing to delete off Linux.
func deleteLink(string) error { return nil }
