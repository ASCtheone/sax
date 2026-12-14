package vmm

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// initrdDirs are created in the initramfs next to /init.
var initrdDirs = []string{"dev", "proc", "sys", "run", "tmp"}

// WriteInitrd writes a newc cpio archive holding the agent as /init.
func WriteInitrd(w io.Writer, agent []byte) error {
	ino := 1
	entry := func(name string, mode uint32, data []byte) error {
		hdr := fmt.Sprintf("070701%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X",
			ino, mode, 0, 0, 1, 0, len(data), 0, 0, 0, 0, len(name)+1, 0)
		ino++
		if _, err := io.WriteString(w, hdr+name+"\x00"); err != nil {
			return err
		}
		if err := pad(w, len(hdr)+len(name)+1); err != nil {
			return err
		}
		if _, err := w.Write(data); err != nil {
			return err
		}
		return pad(w, len(data))
	}
	for _, d := range initrdDirs {
		if err := entry(d, 0o040755, nil); err != nil {
			return err
		}
	}
	if err := entry("init", 0o100755, agent); err != nil {
		return err
	}
	return entry("TRAILER!!!", 0, nil)
}

func pad(w io.Writer, n int) error {
	if r := n % 4; r != 0 {
		_, err := w.Write(make([]byte, 4-r))
		return err
	}
	return nil
}

// Initrd returns the path of an initramfs for the agent at agentPath,
// building it in dir on first use. The file name carries the agent's hash,
// so a new agent gets a new initramfs and a running VM keeps its own.
func Initrd(dir, agentPath string) (string, error) {
	agent, err := os.ReadFile(agentPath)
	if err != nil {
		return "", fmt.Errorf("read agent: %w", err)
	}
	sum := sha256.Sum256(agent)
	out := filepath.Join(dir, "initrd-"+hex.EncodeToString(sum[:8])+".cpio")
	if _, err := os.Stat(out); err == nil {
		return out, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, ".initrd-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	if err := WriteInitrd(f, agent); err != nil {
		f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return out, os.Rename(f.Name(), out)
}
