//go:build !linux

package volumes

import "os"

// xattrRecords: extended attributes are kept on Linux only.
func xattrRecords(*os.File) map[string]string { return nil }

// setXattrs: extended attributes are kept on Linux only.
func setXattrs(*os.File, map[string]string) {}
