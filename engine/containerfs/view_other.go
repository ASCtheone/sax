//go:build !linux

package containerfs

// Open is Linux only.
func Open(string, []Bind) (*View, error) { return nil, errUnsupported }
