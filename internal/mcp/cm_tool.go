package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/asc/sax/internal/machine"
)

// Bounds for what the sax_cm_* and sax_cmm_* tools return: logs and
// command output are capped, never streamed.
const (
	defaultLogLines = 100
	maxLogLines     = 5000
	maxOutputBytes  = 64 << 10 // per stream; the tail is kept

	defaultCMTimeout = 2 * time.Minute  // one API round of calls
	longCMTimeout    = 10 * time.Minute // pulls, up, machine start
	defaultRunWait   = 120              // seconds an attached run or exec may take
	maxRunWait       = 600
)

// cmTool is one sax_cm_* / sax_cmm_* tool: run gets the call's arguments
// and returns a value that is sent back as JSON.
type cmTool struct {
	name, desc string
	props      map[string]interface{}
	required   []string
	timeout    time.Duration // 0: defaultCMTimeout
	run        func(ctx context.Context, a toolArgs) (any, error)
}

func registerCMTools(s *Server, tools []cmTool) {
	for _, t := range tools {
		s.RegisterTool(ToolDef{
			Name:        t.name,
			Description: t.desc,
			InputSchema: InputSchema{Type: "object", Properties: t.props, Required: t.required},
		}, t.handle)
	}
}

// handle checks the required arguments, runs the tool under its timeout
// and renders the result.
func (t cmTool) handle(params map[string]interface{}) ToolResult {
	a := toolArgs(params)
	for _, key := range t.required {
		if !a.has(key) {
			return errorResult(key + " is required")
		}
	}
	timeout := t.timeout
	if timeout == 0 {
		timeout = defaultCMTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	v, err := t.run(ctx, a)
	if err != nil {
		return errorResult(fmt.Sprintf("%s: %v", t.name, err))
	}
	return jsonResult(v)
}

func jsonResult(v any) ToolResult {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return errorResult(fmt.Sprintf("encode result: %v", err))
	}
	return textResult(string(b))
}

// toolArgs are a tool call's arguments as JSON decoded them.
type toolArgs map[string]interface{}

// has reports a non-empty argument.
func (a toolArgs) has(key string) bool {
	switch v := a[key].(type) {
	case nil:
		return false
	case string:
		return v != ""
	case []interface{}:
		return len(v) > 0
	}
	return true
}

func (a toolArgs) str(key string) string {
	v, _ := a[key].(string)
	return v
}

func (a toolArgs) boolean(key string) bool {
	v, _ := a[key].(bool)
	return v
}

// boolOr is the boolean argument, def when absent.
func (a toolArgs) boolOr(key string, def bool) bool {
	if v, ok := a[key].(bool); ok {
		return v
	}
	return def
}

// integer is a positive whole-number argument, def when absent or not
// positive.
func (a toolArgs) integer(key string, def int) int {
	if n, ok := a[key].(float64); ok && n > 0 {
		return int(n)
	}
	return def
}

// strs is a string array argument; a single string counts as one item.
func (a toolArgs) strs(key string) []string {
	switch v := a[key].(type) {
	case string:
		if v == "" {
			return nil
		}
		return []string{v}
	case []interface{}:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// machineName is the machine argument, "default" when absent.
func (a toolArgs) machineName() string {
	if m := a.str("machine"); m != "" {
		return m
	}
	return machine.DefaultName
}

// lines is the lines argument clamped to (0, maxLogLines].
func (a toolArgs) lines() int {
	return min(a.integer("lines", defaultLogLines), maxLogLines)
}

// waitSeconds is the timeout argument clamped to (0, maxRunWait].
func (a toolArgs) waitSeconds() time.Duration {
	return time.Duration(min(a.integer("timeout", defaultRunWait), maxRunWait)) * time.Second
}

func boolProp(desc string) map[string]interface{} {
	return map[string]interface{}{"type": "boolean", "description": desc}
}

func intProp(desc string) map[string]interface{} {
	return map[string]interface{}{"type": "integer", "description": desc}
}

func arrayProp(desc string) map[string]interface{} {
	return map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}, "description": desc}
}

// props builds a schema's properties; the machine argument is added to
// every engine tool.
func props(kv ...interface{}) map[string]interface{} {
	out := map[string]interface{}{
		"machine": stringProp(`sax machine (default "default"; on Linux the engine on this host)`),
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i].(string)] = kv[i+1]
	}
	return out
}

// boundedBuffer keeps the last max bytes written to it.
type boundedBuffer struct {
	mu      sync.Mutex
	max     int
	buf     []byte
	dropped int64
}

func newBoundedBuffer() *boundedBuffer { return &boundedBuffer{max: maxOutputBytes} }

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if over := len(b.buf) - b.max; over > 0 {
		b.dropped += int64(over)
		b.buf = append([]byte(nil), b.buf[over:]...)
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

// Truncated reports whether older output was dropped.
func (b *boundedBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.dropped > 0
}
