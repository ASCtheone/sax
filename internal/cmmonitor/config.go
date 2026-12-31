package cmmonitor

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	units "github.com/docker/go-units"
)

// Config is the monitor's configuration.
type Config struct {
	Engine          string // Docker API socket
	Project         string // only this compose project; empty: all containers
	Webhooks        []Webhook
	Listen          string // /health and /metrics; empty: off
	Root            string // engine root, for the disk check
	DownAfter       time.Duration
	PingInterval    time.Duration
	DiskInterval    time.Duration
	RefreshInterval time.Duration // container list for /health
	Disk            DiskLimits
	Cooldown        time.Duration // per container and kind
	LoopCount       int
	LoopWindow      time.Duration
	ManualWindow    time.Duration
	// Kubeconfig is the sax k cluster to watch: a file, "auto" (sax k's
	// admin kubeconfig if there is one) or "off". ResolveKubeconfig reads it.
	Kubeconfig   string
	PendingAfter time.Duration // a pod Pending this long alerts
}

// Defaults.
const (
	DefaultEngine = "/run/sax/engine.sock"
	DefaultListen = "127.0.0.1:9419"
	DefaultRoot   = "/var/lib/sax"
)

// flagSpec is one setting: its flag, environment variable and default.
type flagSpec struct{ name, env, def, help string }

var flagSpecs = []flagSpec{
	{"engine", "SAX_ENGINE_SOCK", DefaultEngine, "the engine's Docker API socket"},
	{"project", "SAX_MONITOR_PROJECT", "", "only alert on this compose project's containers"},
	{"format", "SAX_MONITOR_FORMAT", "json", "webhook payload: json, slack (also Discord's /slack) or ntfy"},
	{"listen", "SAX_MONITOR_LISTEN", DefaultListen, "address for GET /health and /metrics (empty: off)"},
	{"root", "SAX_MONITOR_ROOT", DefaultRoot, "the engine's root, whose filesystem the disk check watches"},
	{"down-after", "SAX_MONITOR_DOWN_AFTER", "30s", "alert when the engine has not answered for this long"},
	{"disk-min-percent", "SAX_MONITOR_DISK_MIN_PERCENT", "10", "alert below this % free (0: off)"},
	{"disk-min-free", "SAX_MONITOR_DISK_MIN_FREE", "5GiB", "alert below this much free (0: off)"},
	{"cooldown", "SAX_MONITOR_COOLDOWN", "5m", "at most one alert per container and kind in this time; the rest are counted"},
	{"restart-count", "SAX_MONITOR_RESTART_COUNT", "3", "dies of one container within --restart-window that make a restart loop (0: off)"},
	{"restart-window", "SAX_MONITOR_RESTART_WINDOW", "5m", "the restart loop window"},
	{"kubeconfig", "SAX_MONITOR_KUBECONFIG", "auto", "a sax k cluster to watch: a kubeconfig, auto (sax k's admin kubeconfig if present) or off"},
	{"k-pending-after", "SAX_MONITOR_K_PENDING_AFTER", "5m", "alert on a cluster pod Pending this long"},
}

// ParseConfig reads the flags in args over the environment (lookup).
// --webhook may repeat; SAX_MONITOR_WEBHOOK holds a space- or
// comma-separated list used when no --webhook is given.
func ParseConfig(args []string, lookup func(string) (string, bool)) (Config, error) {
	fs := flag.NewFlagSet("sax cm monitor", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	vals := make(map[string]*string, len(flagSpecs))
	for _, s := range flagSpecs {
		def := s.def
		if v, ok := lookup(s.env); ok {
			def = v
		}
		vals[s.name] = fs.String(s.name, def, s.help)
	}
	var hooks multiFlag
	fs.Var(&hooks, "webhook", "")
	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	if fs.NArg() > 0 {
		return Config{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if len(hooks) == 0 {
		env, _ := lookup("SAX_MONITOR_WEBHOOK")
		hooks = strings.FieldsFunc(env, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' })
	}
	return buildConfig(func(n string) string { return *vals[n] }, hooks)
}

// buildConfig converts and checks the settings.
func buildConfig(get func(string) string, hooks []string) (Config, error) {
	c := Config{
		Engine: get("engine"), Project: get("project"), Listen: get("listen"), Root: get("root"),
		PingInterval: 5 * time.Second, DiskInterval: time.Minute, RefreshInterval: 15 * time.Second,
		ManualWindow: 2 * time.Minute, Kubeconfig: get("kubeconfig"),
	}
	format, err := ParseFormat(get("format"))
	if err != nil {
		return Config{}, fmt.Errorf("--format: %w", err)
	}
	for _, h := range hooks {
		w, err := ParseWebhook(h, format)
		if err != nil {
			return Config{}, err
		}
		c.Webhooks = append(c.Webhooks, w)
	}
	var errs []error
	c.DownAfter = parseDuration(get, "down-after", &errs)
	c.Cooldown = parseDuration(get, "cooldown", &errs)
	c.LoopWindow = parseDuration(get, "restart-window", &errs)
	c.LoopCount = parseInt(get, "restart-count", &errs)
	c.PendingAfter = parseDuration(get, "k-pending-after", &errs)
	c.Disk = DiskLimits{MinPercent: parsePercent(get, "disk-min-percent", &errs), MinFree: parseSize(get, "disk-min-free", &errs)}
	if c.Engine == "" {
		errs = append(errs, errors.New("--engine: empty"))
	}
	return c, errors.Join(errs...)
}

func parseDuration(get func(string) string, name string, errs *[]error) time.Duration {
	d, err := time.ParseDuration(get(name))
	if err != nil || d < 0 {
		*errs = append(*errs, fmt.Errorf("--%s: want a duration such as 30s or 5m, got %q", name, get(name)))
	}
	return d
}

func parseInt(get func(string) string, name string, errs *[]error) int {
	n, err := strconv.Atoi(get(name))
	if err != nil || n < 0 {
		*errs = append(*errs, fmt.Errorf("--%s: want a whole number, got %q", name, get(name)))
	}
	return n
}

func parsePercent(get func(string) string, name string, errs *[]error) float64 {
	p, err := strconv.ParseFloat(strings.TrimSuffix(get(name), "%"), 64)
	if err != nil || p < 0 || p > 100 {
		*errs = append(*errs, fmt.Errorf("--%s: want 0-100, got %q", name, get(name)))
	}
	return p
}

func parseSize(get func(string) string, name string, errs *[]error) uint64 {
	n, err := units.RAMInBytes(get(name))
	if err != nil || n < 0 {
		*errs = append(*errs, fmt.Errorf("--%s: want a size such as 5GiB, got %q", name, get(name)))
		return 0
	}
	return uint64(n)
}

// multiFlag is a repeatable string flag.
type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }

func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

// FlagHelp describes the flags, for the usage text.
func FlagHelp() string {
	var b strings.Builder
	b.WriteString("  --webhook URL           where alerts go (repeatable; FORMAT+URL sets its format) [SAX_MONITOR_WEBHOOK]\n")
	for _, s := range flagSpecs {
		def := ""
		if s.def != "" {
			def = " (default " + s.def + ")"
		}
		fmt.Fprintf(&b, "  --%-21s %s%s [%s]\n", s.name+" X", s.help, def, s.env)
	}
	return strings.TrimRight(b.String(), "\n")
}
