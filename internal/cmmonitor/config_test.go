package cmmonitor

import (
	"strings"
	"testing"
	"time"
)

func lookupOf(env map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := env[k]; return v, ok }
}

func TestParseConfigDefaults(t *testing.T) {
	c, err := ParseConfig(nil, lookupOf(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.Engine != DefaultEngine || c.Listen != DefaultListen || c.Root != DefaultRoot || c.DownAfter != 30*time.Second ||
		c.Cooldown != 5*time.Minute || c.LoopCount != 3 || c.LoopWindow != 5*time.Minute ||
		c.Disk.MinPercent != 10 || c.Disk.MinFree != 5<<30 || len(c.Webhooks) != 0 {
		t.Fatalf("%+v", c)
	}
}

func TestParseConfigEnvAndFlags(t *testing.T) {
	env := map[string]string{
		"SAX_MONITOR_WEBHOOK":  "https://a.example.test/1, ntfy+https://b.example.test/2",
		"SAX_MONITOR_FORMAT":   "slack",
		"SAX_MONITOR_LISTEN":   "",
		"SAX_MONITOR_PROJECT":  "shop",
		"SAX_ENGINE_SOCK":      "/tmp/e.sock",
		"SAX_MONITOR_COOLDOWN": "1m",
	}
	c, err := ParseConfig(nil, lookupOf(env))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Webhooks) != 2 || c.Webhooks[0].Format != FormatSlack || c.Webhooks[1].Format != FormatNtfy ||
		c.Listen != "" || c.Project != "shop" || c.Engine != "/tmp/e.sock" || c.Cooldown != time.Minute {
		t.Fatalf("%+v", c)
	}
	// flags win; --webhook replaces the environment's list
	c, err = ParseConfig([]string{"--webhook", "https://c.example.test/3", "--webhook=https://d.example.test/4",
		"--format", "json", "--project", "blog", "--disk-min-free", "0", "--disk-min-percent", "5%", "--restart-count", "0"}, lookupOf(env))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Webhooks) != 2 || c.Webhooks[0].URL != "https://c.example.test/3" || c.Webhooks[0].Format != FormatJSON ||
		c.Project != "blog" || c.Disk.MinFree != 0 || c.Disk.MinPercent != 5 || c.LoopCount != 0 {
		t.Fatalf("%+v", c)
	}
}

func TestParseConfigErrors(t *testing.T) {
	for _, args := range [][]string{
		{"--format", "xml"},
		{"--webhook", "ftp://x.test/"},
		{"--down-after", "soon"},
		{"--cooldown", "-1s"},
		{"--restart-count", "-2"},
		{"--disk-min-percent", "150"},
		{"--disk-min-free", "lots"},
		{"--engine", ""},
		{"--nope"},
		{"extra"},
	} {
		if _, err := ParseConfig(args, lookupOf(nil)); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
	_, err := ParseConfig([]string{"--webhook", "ftp://x.test/secret-token"}, lookupOf(nil))
	if err == nil || strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("error leaks the URL: %v", err)
	}
}

func TestFlagHelp(t *testing.T) {
	h := FlagHelp()
	for _, s := range []string{"--webhook", "--project", "--listen", "SAX_MONITOR_WEBHOOK", "SAX_MONITOR_DOWN_AFTER"} {
		if !strings.Contains(h, s) {
			t.Errorf("help lacks %s", s)
		}
	}
}
