package networks

import (
	"errors"
	"fmt"

	"github.com/vishvananda/netlink"
)

// deleteLink removes a network interface; a missing one is fine (a
// bridge exists only once a container joined its network).
func deleteLink(name string) error {
	l, err := netlink.LinkByName(name)
	if err != nil {
		var nf netlink.LinkNotFoundError
		if errors.As(err, &nf) {
			return nil
		}
		return fmt.Errorf("find %s: %w", name, err)
	}
	if err := netlink.LinkDel(l); err != nil {
		return fmt.Errorf("delete %s: %w", name, err)
	}
	return nil
}
