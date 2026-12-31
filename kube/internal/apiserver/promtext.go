package apiserver

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// promSample is a line of Prometheus' text format: a metric, its labels,
// its value and its time (zero: none given).
type promSample struct {
	name   string
	labels map[string]string
	value  float64
	time   time.Time
}

// parsePromText reads the text format as kubelet's /metrics/resource
// writes it: comments, and samples with labels and a time in ms.
func parsePromText(r io.Reader) ([]promSample, error) {
	var out []promSample
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		s, err := parsePromLine(line)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		out = append(out, s)
	}
	return out, sc.Err()
}

func parsePromLine(line string) (promSample, error) {
	var s promSample
	end := strings.IndexAny(line, "{ ")
	if end <= 0 {
		return s, fmt.Errorf("no value in %q", line)
	}
	s.name, line = line[:end], line[end:]
	if strings.HasPrefix(line, "{") {
		labels, rest, err := parsePromLabels(line[1:])
		if err != nil {
			return s, err
		}
		s.labels, line = labels, rest
	}
	f := strings.Fields(line)
	if len(f) == 0 || len(f) > 2 {
		return s, fmt.Errorf("%s: want a value and maybe a time, not %q", s.name, line)
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return s, fmt.Errorf("%s: %w", s.name, err)
	}
	s.value = v
	if len(f) == 2 {
		ms, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil {
			return s, fmt.Errorf("%s: time: %w", s.name, err)
		}
		s.time = time.UnixMilli(ms)
	}
	return s, nil
}

// parsePromLabels reads name="value",... up to the closing brace, and is
// what follows it.
func parsePromLabels(in string) (map[string]string, string, error) {
	labels := map[string]string{}
	for {
		in = strings.TrimLeft(in, " ,")
		if strings.HasPrefix(in, "}") {
			return labels, in[1:], nil
		}
		eq := strings.Index(in, `="`)
		if eq <= 0 {
			return nil, "", fmt.Errorf("bad labels at %q", in)
		}
		name := strings.TrimSpace(in[:eq])
		val, rest, err := unquoteLabel(in[eq+2:])
		if err != nil {
			return nil, "", err
		}
		labels[name], in = val, rest
	}
}

// unquoteLabel reads a label value up to its closing quote, undoing the
// format's escapes (\\, \" and \n).
func unquoteLabel(in string) (string, string, error) {
	var b strings.Builder
	for i := 0; i < len(in); i++ {
		switch c := in[i]; {
		case c == '"':
			return b.String(), in[i+1:], nil
		case c == '\\' && i+1 < len(in):
			i++
			if in[i] == 'n' {
				b.WriteByte('\n')
			} else {
				b.WriteByte(in[i])
			}
		default:
			b.WriteByte(c)
		}
	}
	return "", "", fmt.Errorf("unterminated label value")
}
