package containers

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"math/big"
	"strings"
	"syscall"
	"time"

	"github.com/docker/go-units"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/sys/signal"

	"github.com/asc/sax/engine/errs"
)

const defaultPath = "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// mergeEntryCmd applies dockerd's merge: a non-empty container entrypoint
// replaces the image's and drops the image's cmd; an empty one
// (--entrypoint "") only clears the entrypoint; a container cmd always wins.
func mergeEntryCmd(imgEP, imgCmd, ep, cmd []string) (entry, args []string) {
	entry, args = ep, cmd
	if len(ep) == 0 {
		if len(cmd) == 0 {
			args = imgCmd
		}
		if ep == nil {
			entry = imgEP
		}
	}
	return entry, args
}

// resolveArgs is the process path and arguments after mergeEntryCmd.
func resolveArgs(imgEP, imgCmd, ep, cmd []string) (string, []string, error) {
	entry, args := mergeEntryCmd(imgEP, imgCmd, ep, cmd)
	all := append(append([]string{}, entry...), args...)
	if len(all) == 0 {
		return "", nil, errs.Invalid("no command specified")
	}
	return all[0], all[1:], nil
}

// mergeEnv overlays container env on image env by key, keeping order.
func mergeEnv(image, ctr []string) []string {
	var out []string
	index := map[string]int{}
	set := func(kv string) {
		k, _, _ := strings.Cut(kv, "=")
		if i, ok := index[k]; ok {
			out[i] = kv
			return
		}
		index[k] = len(out)
		out = append(out, kv)
	}
	for _, kv := range image {
		set(kv)
	}
	for _, kv := range ctr {
		set(kv)
	}
	if _, ok := index["PATH"]; !ok {
		out = append([]string{defaultPath}, out...)
	}
	return out
}

// statusText is docker ps's STATUS column.
func statusText(st State, now time.Time) string {
	switch st.Status {
	case container.StateRunning:
		return "Up " + units.HumanDuration(now.Sub(st.StartedAt))
	case container.StateExited:
		if st.FinishedAt.IsZero() {
			return fmt.Sprintf("Exited (%d)", st.ExitCode)
		}
		return fmt.Sprintf("Exited (%d) %s ago", st.ExitCode, units.HumanDuration(now.Sub(st.FinishedAt)))
	case container.StateRemoving:
		return "Removal In Progress"
	case container.StateDead:
		return "Dead"
	}
	return "Created"
}

var (
	nameLeft  = []string{"amber", "brisk", "calm", "deft", "eager", "fond", "gentle", "hardy", "jolly", "keen", "lucid", "merry", "nimble", "plucky", "quiet", "rapid", "sly", "tidy", "vivid", "witty", "zesty", "bold", "crisp", "dapper"}
	nameRight = []string{"otter", "heron", "lynx", "badger", "falcon", "gecko", "ibis", "jackal", "koala", "lemur", "marten", "newt", "osprey", "puffin", "quokka", "raven", "stoat", "tapir", "urchin", "vole", "walrus", "yak", "zebu", "bison"}
)

// randomName picks an adjective_animal name not taken.
func randomName(taken func(string) bool) string {
	for i := 0; ; i++ {
		n := pick(nameLeft) + "_" + pick(nameRight)
		if i > 10 {
			n += fmt.Sprint(i)
		}
		if !taken(n) {
			return n
		}
	}
}

func pick(s []string) string {
	i, err := rand.Int(rand.Reader, big.NewInt(int64(len(s))))
	if err != nil {
		return s[0]
	}
	return s[i.Int64()]
}

// newID is a random 64-hex container ID.
func newID() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand: " + err.Error())
	}
	return hex.EncodeToString(b)
}

// parseSignal accepts KILL, SIGKILL, 9; empty means def.
func parseSignal(s string, def syscall.Signal) (syscall.Signal, error) {
	if s == "" {
		return def, nil
	}
	sig, err := signal.ParseSignal(strings.ToUpper(s))
	if err != nil {
		return 0, errs.Invalid(fmt.Sprintf("invalid signal: %s", s))
	}
	return sig, nil
}

// unsupported rejects options sax does not implement yet instead of
// silently ignoring them.
func unsupported(cfg *container.Config, hc *container.HostConfig) error {
	later := func(what, milestone string) error {
		return errs.Invalid(fmt.Sprintf("%s: not supported by sax yet (planned for %s)", what, milestone))
	}
	switch {
	case len(hc.Binds) > 0 || len(hc.Mounts) > 0 || len(hc.VolumesFrom) > 0 || len(cfg.Volumes) > 0:
		return later("volumes and bind mounts", "milestone 1.5")
	case len(hc.PortBindings) > 0 || hc.PublishAllPorts:
		return later("port publishing", "milestone 1.4")
	case hc.RestartPolicy.Name != "" && hc.RestartPolicy.Name != container.RestartPolicyDisabled:
		return later("restart policies", "milestone 1.5")
	}
	switch hc.NetworkMode {
	case "", "default", "bridge", "host", "none":
		return nil
	}
	return later("network mode "+string(hc.NetworkMode), "milestone 1.4")
}

// mergeLabels overlays container labels on image labels.
func mergeLabels(image, ctr map[string]string) map[string]string {
	out := make(map[string]string, len(image)+len(ctr))
	for k, v := range image {
		out[k] = v
	}
	for k, v := range ctr {
		out[k] = v
	}
	return out
}
