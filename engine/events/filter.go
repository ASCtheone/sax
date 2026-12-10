package events

import (
	"fmt"
	"strings"

	"github.com/moby/moby/api/types/events"

	"github.com/asc/sax/engine/errs"
)

// Filter selects events with dockerd's rules: different keys must all
// match, any value of one key may.
type Filter map[string][]string

var filterKeys = map[string]bool{"container": true, "event": true, "image": true, "label": true, "network": true,
	"type": true, "volume": true, "daemon": true, "scope": true, "plugin": true, "node": true, "service": true,
	"secret": true, "config": true}

// NewFilter validates a /events filters argument.
func NewFilter(f map[string][]string) (Filter, error) {
	for k := range f {
		if !filterKeys[k] {
			return nil, errs.Invalid(fmt.Sprintf("invalid filter '%s'", k))
		}
	}
	return Filter(f), nil
}

// Include reports whether f selects msg.
func (f Filter) Include(msg events.Message) bool {
	a := msg.Actor
	return f.any("type", func(v string) bool { return v == string(msg.Type) }) &&
		f.any("event", func(v string) bool { return v == string(msg.Action) || v == actionBase(msg.Action) }) &&
		f.any("scope", func(v string) bool { return v == "local" }) &&
		f.named("container", msg, events.ContainerEventType) &&
		f.named("network", msg, events.NetworkEventType) &&
		f.named("volume", msg, events.VolumeEventType) &&
		f.named("daemon", msg, events.DaemonEventType) &&
		f.matchImage(msg) &&
		f.all("label", func(v string) bool {
			k, val, withValue := strings.Cut(v, "=")
			got, ok := a.Attributes[k]
			return ok && (!withValue || got == val)
		}) &&
		f.none("plugin", "node", "service", "secret", "config") // swarm and plugins: none here
}

// named matches the actor's ID (by prefix) or its name attribute, for
// events of typ; a filter on typ excludes other types, as in dockerd.
func (f Filter) named(key string, msg events.Message, typ events.Type) bool {
	vals, ok := f[key]
	if !ok {
		return true
	}
	if msg.Type != typ {
		return false
	}
	for _, v := range vals {
		if strings.HasPrefix(msg.Actor.ID, v) || strings.HasPrefix(msg.Actor.Attributes["name"], v) { // dockerd's FuzzyMatch
			return true
		}
	}
	return false
}

// matchImage matches container events by their image and image events by
// their name or ID, with or without the tag.
func (f Filter) matchImage(msg events.Message) bool {
	vals, ok := f["image"]
	if !ok {
		return true
	}
	attr := "image"
	if msg.Type == events.ImageEventType {
		attr = "name"
	}
	cands := []string{msg.Actor.ID, msg.Actor.Attributes[attr]}
	for _, v := range vals {
		for _, c := range cands {
			if c != "" && (c == v || stripTag(c) == v) {
				return true
			}
		}
	}
	return false
}

func (f Filter) any(key string, fn func(string) bool) bool {
	vals, ok := f[key]
	if !ok {
		return true
	}
	for _, v := range vals {
		if fn(v) {
			return true
		}
	}
	return false
}

func (f Filter) all(key string, fn func(string) bool) bool {
	for _, v := range f[key] {
		if !fn(v) {
			return false
		}
	}
	return true
}

func (f Filter) none(keys ...string) bool {
	for _, k := range keys {
		if len(f[k]) > 0 {
			return false
		}
	}
	return true
}

// actionBase is "exec_start" for "exec_start: sh -c ...".
func actionBase(a events.Action) string {
	base, _, _ := strings.Cut(string(a), ":")
	return base
}

// stripTag drops a ":tag" (not a registry port) from an image reference.
func stripTag(ref string) string {
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		return ref[:i]
	}
	return ref
}
