package cmmonitor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Format is a webhook's payload format.
type Format string

// The formats.
const (
	FormatJSON  Format = "json"  // the Alert as JSON
	FormatSlack Format = "slack" // {"text": ...}: Slack, Discord's /slack, Mattermost
	FormatNtfy  Format = "ntfy"  // plain text with Title, Priority and Tags headers
)

// ParseFormat checks a format name.
func ParseFormat(s string) (Format, error) {
	switch f := Format(strings.ToLower(strings.TrimSpace(s))); f {
	case FormatJSON, FormatSlack, FormatNtfy:
		return f, nil
	}
	return "", fmt.Errorf("unknown format %q (json, slack or ntfy)", s)
}

// Webhook is where alerts go and in which format.
type Webhook struct {
	URL    string
	Format Format
}

// ParseWebhook reads URL, or FORMAT+URL (slack+https://...) to override
// the default format for this one.
func ParseWebhook(spec string, def Format) (Webhook, error) {
	spec = strings.TrimSpace(spec)
	format := def
	if pre, rest, ok := strings.Cut(spec, "+"); ok && !strings.Contains(pre, ":") {
		f, err := ParseFormat(pre)
		if err != nil {
			return Webhook{}, err
		}
		format, spec = f, rest
	}
	u, err := url.Parse(spec)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return Webhook{}, fmt.Errorf("webhook %s: want an http(s) URL", Redact(spec))
	}
	return Webhook{URL: spec, Format: format}, nil
}

// String is the webhook with its URL redacted.
func (w Webhook) String() string { return string(w.Format) + "+" + Redact(w.URL) }

// Redact keeps a URL's scheme and host: its path, query and user info
// often hold a token.
func Redact(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "<webhook>"
	}
	s := u.Scheme + "://" + u.Host
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
		s += "/…"
	}
	return s
}

// request builds the POST that delivers a to w.
func (w Webhook) request(ctx context.Context, a Alert) (*http.Request, error) {
	body, ctype, err := payload(w.Format, a)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.URL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("webhook %s: %w", Redact(w.URL), err)
	}
	req.Header.Set("Content-Type", ctype)
	req.Header.Set("User-Agent", "sax-monitor")
	if w.Format == FormatNtfy {
		req.Header.Set("Title", a.Title)
		req.Header.Set("Priority", ntfyPriority(a.Severity))
		req.Header.Set("Tags", ntfyTag(a.Severity))
	}
	return req, nil
}

// payload is a's body in format f and its content type.
func payload(f Format, a Alert) ([]byte, string, error) {
	switch f {
	case FormatSlack:
		b, err := json.Marshal(map[string]string{"text": fmt.Sprintf("%s *%s*\n%s", slackIcon(a.Severity), a.Title, a.body())})
		return b, "application/json", err
	case FormatNtfy:
		return []byte(a.body()), "text/plain; charset=utf-8", nil
	}
	b, err := json.Marshal(a)
	return b, "application/json", err
}

func slackIcon(s Severity) string {
	switch s {
	case SevCritical:
		return ":rotating_light:"
	case SevWarning:
		return ":warning:"
	case SevResolved:
		return ":white_check_mark:"
	}
	return ":information_source:"
}

func ntfyPriority(s Severity) string {
	switch s {
	case SevCritical:
		return "high"
	case SevWarning:
		return "default"
	}
	return "low"
}

func ntfyTag(s Severity) string {
	switch s {
	case SevCritical:
		return "rotating_light"
	case SevWarning:
		return "warning"
	case SevResolved:
		return "white_check_mark"
	}
	return "information_source"
}
