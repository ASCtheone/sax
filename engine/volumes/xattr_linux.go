package volumes

import (
	"bytes"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// paxXattr prefixes an extended attribute in a PAX header, as GNU tar
// and Docker write them.
const paxXattr = "SCHILY.xattr."

// xattrRecords is f's extended attributes as PAX records; nil when it has
// none or they can't be read (a filesystem without them).
func xattrRecords(f *os.File) map[string]string {
	fd := int(f.Fd())
	size, err := unix.Flistxattr(fd, nil)
	if err != nil || size <= 0 {
		return nil
	}
	buf := make([]byte, size)
	if size, err = unix.Flistxattr(fd, buf); err != nil {
		return nil
	}
	out := map[string]string{}
	for _, name := range bytes.Split(buf[:size], []byte{0}) {
		if len(name) == 0 {
			continue
		}
		if v, ok := getXattr(fd, string(name)); ok {
			out[paxXattr+string(name)] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func getXattr(fd int, name string) (string, bool) {
	size, err := unix.Fgetxattr(fd, name, nil)
	if err != nil {
		return "", false
	}
	buf := make([]byte, size)
	if size, err = unix.Fgetxattr(fd, name, buf); err != nil {
		return "", false
	}
	return string(buf[:size]), true
}

// setXattrs restores the PAX records' extended attributes on f. Those the
// filesystem or the engine's privileges refuse are skipped: they are kept
// where cheap, not guaranteed.
func setXattrs(f *os.File, records map[string]string) {
	for k, v := range records {
		if name, ok := strings.CutPrefix(k, paxXattr); ok {
			_ = unix.Fsetxattr(int(f.Fd()), name, []byte(v), 0)
		}
	}
}
