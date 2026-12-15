// mkinitrd writes a gzip'd newc cpio initramfs without needing root:
//
//	mkinitrd -o out/initrd.gz /init=out/sax-init /bin/ss=out/ss /bin/sax-init=@/init
//
// /dst=@target makes /dst a symlink to target. It always adds /dev/console
// (char 5:1) and the parent directories of every file.
package main

import (
	"compress/gzip"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path"
	"sort"
	"strings"
)

const (
	modeDir  = 0o040000
	modeFile = 0o100000
	modeChr  = 0o020000
	modeLink = 0o120000
)

type writer struct {
	w   io.Writer
	ino uint32
}

func (c *writer) entry(name string, mode, rmaj, rmin uint32, data []byte) error {
	c.ino++
	name = strings.TrimPrefix(name, "/")
	hdr := fmt.Sprintf("070701%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X",
		c.ino, mode, 0, 0, 1, 0, len(data), 0, 0, rmaj, rmin, len(name)+1, 0)
	if _, err := io.WriteString(c.w, hdr+name+"\x00"); err != nil {
		return err
	}
	if err := c.pad(len(hdr) + len(name) + 1); err != nil {
		return err
	}
	if _, err := c.w.Write(data); err != nil {
		return err
	}
	return c.pad(len(data))
}

func (c *writer) pad(n int) error {
	if r := n % 4; r != 0 {
		_, err := c.w.Write(make([]byte, 4-r))
		return err
	}
	return nil
}

func main() {
	out := flag.String("o", "initrd.gz", "output file")
	flag.Parse()

	files := map[string]string{}
	dirs := map[string]bool{"dev": true, "proc": true, "sys": true, "tmp": true, "bin": true}
	for _, arg := range flag.Args() {
		dst, src, ok := strings.Cut(arg, "=")
		if !ok {
			log.Fatalf("bad arg %q, want /dst=src", arg)
		}
		dst = strings.TrimPrefix(dst, "/")
		files[dst] = src
		for d := path.Dir(dst); d != "." && d != "/"; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	if err := write(*out, dirs, files); err != nil {
		log.Fatal(err)
	}
}

func write(out string, dirs map[string]bool, files map[string]string) error {
	f, err := os.Create(out)
	if err != nil {
		return fmt.Errorf("create %s: %w", out, err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	c := &writer{w: gz}

	for _, d := range sortedKeys(dirs) {
		if err := c.entry(d, modeDir|0o755, 0, 0, nil); err != nil {
			return err
		}
	}
	if err := c.entry("dev/console", modeChr|0o600, 5, 1, nil); err != nil {
		return err
	}
	for _, dst := range sortedKeys(files) {
		if target, ok := strings.CutPrefix(files[dst], "@"); ok {
			if err := c.entry(dst, modeLink|0o777, 0, 0, []byte(target)); err != nil {
				return err
			}
			continue
		}
		data, err := os.ReadFile(files[dst])
		if err != nil {
			return fmt.Errorf("read %s: %w", files[dst], err)
		}
		if err := c.entry(dst, modeFile|0o755, 0, 0, data); err != nil {
			return err
		}
	}
	if err := c.entry("TRAILER!!!", 0, 0, 0, nil); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	return f.Close()
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
