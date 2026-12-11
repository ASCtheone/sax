package containers

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Security is a container's --security-opt, as dockerd reads them.
type Security struct {
	// Seccomp is "" (the default profile), "unconfined", or a profile in
	// JSON (the docker CLI sends the file's content, not its path).
	Seccomp string
	// AppArmor is "" (the engine's default profile), "unconfined", or the
	// name of a profile loaded on the host.
	AppArmor        string
	NoNewPrivileges bool
	// UnmaskPaths (systempaths=unconfined) drops the masked and read-only
	// /proc and /sys paths.
	UnmaskPaths bool
	// MaskedPaths and ReadonlyPaths replace the default lists when set
	// (HostConfig's, from API clients).
	MaskedPaths, ReadonlyPaths *[]string
	// WritableCgroups mounts /sys/fs/cgroup read-write.
	WritableCgroups bool
	// Label holds SELinux label options (disable, user:, role:, type:,
	// level:), applied where SELinux is enabled.
	Label []string
}

// SetPaths applies HostConfig.MaskedPaths and ReadonlyPaths: nil keeps the
// defaults; both empty is how the docker CLI sends systempaths=unconfined.
func (s *Security) SetPaths(masked, readonly []string) {
	if masked != nil && readonly != nil && len(masked) == 0 && len(readonly) == 0 {
		s.UnmaskPaths = true
		return
	}
	if masked != nil {
		s.MaskedPaths = &masked
	}
	if readonly != nil {
		s.ReadonlyPaths = &readonly
	}
}

// ParseSecurityOpt reads HostConfig.SecurityOpt: key=value, or the old
// key:value form.
func ParseSecurityOpt(opts []string) (Security, error) {
	var s Security
	for _, o := range opts {
		k, v, ok := strings.Cut(o, "=")
		if !ok {
			k, v, ok = strings.Cut(o, ":")
		}
		if !ok && (o == "no-new-privileges" || o == "writable-cgroups") {
			k, v, ok = o, "true", true
		}
		if !ok {
			return Security{}, fmt.Errorf("invalid --security-opt: %q", o)
		}
		var err error
		switch k {
		case "seccomp":
			err = setSeccomp(&s, v)
		case "apparmor":
			if v == "" {
				err = fmt.Errorf("invalid --security-opt apparmor: empty profile")
			}
			s.AppArmor = v
		case "no-new-privileges":
			s.NoNewPrivileges, err = strconv.ParseBool(v)
			if err != nil {
				err = fmt.Errorf("invalid --security-opt no-new-privileges: %q", v)
			}
		case "systempaths":
			if v != "unconfined" {
				err = fmt.Errorf("invalid --security-opt systempaths: %q (only unconfined)", v)
			}
			s.UnmaskPaths = true
		case "writable-cgroups":
			s.WritableCgroups, err = strconv.ParseBool(v)
			if err != nil {
				err = fmt.Errorf("invalid --security-opt writable-cgroups: %q", v)
			}
		case "label":
			s.Label = append(s.Label, v)
		default:
			err = fmt.Errorf("invalid --security-opt: %q", o)
		}
		if err != nil {
			return Security{}, err
		}
	}
	return s, nil
}

func setSeccomp(s *Security, v string) error {
	switch {
	case v == "unconfined" || v == "builtin":
		if v == "unconfined" {
			s.Seccomp = v
		}
		return nil
	case !json.Valid([]byte(v)):
		return fmt.Errorf("invalid --security-opt seccomp: not a JSON profile")
	}
	var p struct {
		DefaultAction string            `json:"defaultAction"`
		Syscalls      []json.RawMessage `json:"syscalls"`
	}
	if json.Unmarshal([]byte(v), &p) != nil || (p.DefaultAction == "" && len(p.Syscalls) == 0) {
		// dockerd would run it unconfined: say so instead
		return fmt.Errorf("invalid --security-opt seccomp: an empty profile; use seccomp=unconfined for none")
	}
	s.Seccomp = v
	return nil
}
