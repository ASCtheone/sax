package cmmonitor

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
)

func TestParseWebhook(t *testing.T) {
	tests := []struct {
		spec   string
		want   Webhook
		bad    bool
		format Format
	}{
		{spec: "https://hooks.example.test/a/b", want: Webhook{URL: "https://hooks.example.test/a/b", Format: FormatJSON}},
		{spec: "slack+https://hooks.example.test/x", want: Webhook{URL: "https://hooks.example.test/x", Format: FormatSlack}},
		{spec: " ntfy+http://ntfy.example.test/topic ", want: Webhook{URL: "http://ntfy.example.test/topic", Format: FormatNtfy}},
		{spec: "https://h.example.test/a+b", want: Webhook{URL: "https://h.example.test/a+b", Format: FormatSlack}, format: FormatSlack},
		{spec: "teams+https://h.example.test/", bad: true},
		{spec: "ftp://h.example.test/", bad: true},
		{spec: "h.example.test/x", bad: true},
		{spec: "https://", bad: true},
	}
	for _, tt := range tests {
		def := tt.format
		if def == "" {
			def = FormatJSON
		}
		got, err := ParseWebhook(tt.spec, def)
		if tt.bad {
			if err == nil {
				t.Errorf("%q accepted", tt.spec)
			}
			continue
		}
		if err != nil || got != tt.want {
			t.Errorf("%q: %+v %v", tt.spec, got, err)
		}
	}
}

func TestRedact(t *testing.T) {
	tests := map[string]string{
		"https://hooks.slack.test/services/T0/B0/secret": "https://hooks.slack.test/…",
		"https://user:pw@ntfy.test/topic?auth=tok":       "https://ntfy.test/…",
		"https://ntfy.test/":                             "https://ntfy.test",
		"https://ntfy.test?x=1":                          "https://ntfy.test/…",
		"not a url":                                      "<webhook>",
	}
	for in, want := range tests {
		if got := Redact(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	w := Webhook{URL: "https://h.test/secret", Format: FormatSlack}
	if s := w.String(); strings.Contains(s, "secret") || s != "slack+https://h.test/…" {
		t.Fatal(s)
	}
}

func TestPayloads(t *testing.T) {
	a := newAlert(KindDie, t0, "die: web", "Container web exited with code 1.").withHost("srv1").withSuppressed(2)
	for _, f := range []Format{FormatJSON, FormatSlack, FormatNtfy} {
		req, err := Webhook{URL: "https://h.test/x", Format: f}.request(context.Background(), a)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(req.Body)
		body := string(b)
		switch f {
		case FormatJSON:
			var got Alert
			if err := json.Unmarshal(b, &got); err != nil || got.Kind != KindDie || got.Suppressed != 2 || got.Host != "srv1" {
				t.Fatalf("json: %s", body)
			}
		case FormatSlack:
			var got map[string]string
			if err := json.Unmarshal(b, &got); err != nil || !strings.Contains(got["text"], "*die: web*") || !strings.Contains(got["text"], "2 more") {
				t.Fatalf("slack: %s", body)
			}
		case FormatNtfy:
			if !strings.HasPrefix(body, "Container web exited") || req.Header.Get("Title") != "die: web" ||
				req.Header.Get("Priority") != "high" || req.Header.Get("Tags") != "rotating_light" {
				t.Fatalf("ntfy: %s %v", body, req.Header)
			}
		}
	}
	if _, err := ParseFormat("xml"); err == nil {
		t.Fatal("xml accepted")
	}
}

func TestSeverities(t *testing.T) {
	want := map[Kind]Severity{
		KindDie: SevCritical, KindOOM: SevCritical, KindRestartLoop: SevCritical, KindEngineDown: SevCritical,
		KindUnhealthy: SevWarning, KindDiskLow: SevWarning,
		KindHealthy: SevResolved, KindEngineUp: SevResolved, KindDiskOK: SevResolved, KindTest: SevInfo,
	}
	for k, s := range want {
		if got := severityOf(k); got != s {
			t.Errorf("%s: %s", k, got)
		}
		// every severity has its icon, priority and tag
		if slackIcon(s) == "" || ntfyPriority(s) == "" || ntfyTag(s) == "" {
			t.Errorf("%s: missing presentation", s)
		}
	}
}
