//go:build darwin

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// mountSpec is one -ws value: HOST[:GUEST][:ro].
type mountSpec struct {
	Host, Guest string
	ReadOnly    bool
}

// mountList implements flag.Value so -ws can be repeated.
type mountList []mountSpec

func (l *mountList) String() string {
	parts := make([]string, len(*l))
	for i, m := range *l {
		parts[i] = m.Host + ":" + m.Guest
	}
	return strings.Join(parts, ",")
}

func (l *mountList) Set(v string) error {
	m, err := parseMount(v)
	if err != nil {
		return err
	}
	*l = append(*l, m)
	return nil
}

// parseMount accepts DIR, DIR:/guest, DIR:ro, or DIR:/guest:ro.
func parseMount(v string) (mountSpec, error) {
	parts := strings.Split(v, ":")
	if len(parts) > 3 || parts[0] == "" {
		return mountSpec{}, fmt.Errorf("bad -ws %q: want HOST[:GUEST][:ro]", v)
	}
	var m mountSpec
	if last := parts[len(parts)-1]; len(parts) > 1 && (last == "ro" || last == "rw") {
		m.ReadOnly = last == "ro"
		parts = parts[:len(parts)-1]
	}
	host, err := filepath.Abs(parts[0])
	if err != nil {
		return m, fmt.Errorf("bad -ws host path %q: %w", parts[0], err)
	}
	m.Host = host
	m.Guest = host
	if len(parts) == 2 {
		m.Guest = filepath.Clean(parts[1])
	}
	return m, m.validate()
}

func (m mountSpec) validate() error {
	st, err := os.Stat(m.Host)
	if err != nil {
		return fmt.Errorf("-ws host dir: %w", err)
	}
	if !st.IsDir() {
		return fmt.Errorf("-ws host path %s is not a directory", m.Host)
	}
	if !filepath.IsAbs(m.Guest) {
		return fmt.Errorf("-ws guest path %q must be absolute", m.Guest)
	}
	if m.Guest == "/" {
		return errors.New("-ws guest path cannot be /")
	}
	// The mapping travels on the kernel command line: no spaces or separators.
	if strings.ContainsAny(m.Guest, " ,=\t\"") {
		return fmt.Errorf("-ws guest path %q may not contain spaces, commas, '=' or quotes", m.Guest)
	}
	return nil
}

// tag is the virtio-fs tag for the i-th mount.
func tag(i int) string { return fmt.Sprintf("ws%d", i) }

// cmdlineArg encodes all mounts as sax.mnt=ws0=/a,ws1=/b:ro for sax-init.
func (l mountList) cmdlineArg() string {
	if len(l) == 0 {
		return ""
	}
	parts := make([]string, len(l))
	for i, m := range l {
		parts[i] = tag(i) + "=" + m.Guest
		if m.ReadOnly {
			parts[i] += ":ro"
		}
	}
	return "sax.mnt=" + strings.Join(parts, ",")
}

// workdir is where commands start: the first mount's guest path.
func (l mountList) workdir() string {
	if len(l) == 0 {
		return ""
	}
	return l[0].Guest
}
