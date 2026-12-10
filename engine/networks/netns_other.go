//go:build !linux

package networks

import "errors"

// HostNetNS needs Linux; elsewhere it only reports that.
type HostNetNS struct{}

var errNoNetNS = errors.New("network namespaces need Linux")

// Create implements NetNS.
func (HostNetNS) Create(string) error { return errNoNetNS }

// Remove implements NetNS.
func (HostNetNS) Remove(string) error { return nil }
