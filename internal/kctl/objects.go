package kctl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// Meta is the part of an object's metadata sax reads.
type Meta struct {
	Name              string            `json:"name"`
	Namespace         string            `json:"namespace,omitempty"`
	Labels            map[string]string `json:"labels,omitempty"`
	CreationTimestamp time.Time         `json:"creationTimestamp"`
	DeletionTimestamp *time.Time        `json:"deletionTimestamp,omitempty"`
}

// Object is an object as the API sent it: its kind and metadata decoded,
// the rest kept in Raw.
type Object struct {
	APIVersion string          `json:"apiVersion"`
	Kind       string          `json:"kind"`
	Metadata   Meta            `json:"metadata"`
	Raw        json.RawMessage `json:"-"`
}

// UnmarshalJSON decodes the header and keeps the whole object.
func (o *Object) UnmarshalJSON(b []byte) error {
	type header Object
	var h header
	if err := json.Unmarshal(b, &h); err != nil {
		return err
	}
	*o = Object(h)
	o.Raw = append(json.RawMessage(nil), b...)
	return nil
}

// MarshalJSON writes the object as it came.
func (o Object) MarshalJSON() ([]byte, error) {
	if len(o.Raw) > 0 {
		return o.Raw, nil
	}
	type header Object
	return json.Marshal(header(o))
}

// Into decodes the whole object into v (a *Pod, *Node, ...).
func (o Object) Into(v any) error {
	if err := json.Unmarshal(o.Raw, v); err != nil {
		return fmt.Errorf("decode %s %s: %w", o.Kind, o.Metadata.Name, err)
	}
	return nil
}

// Ref is the object as kubectl names it: kind/namespace/name.
func (o Object) Ref() string {
	if o.Metadata.Namespace == "" {
		return o.Kind + "/" + o.Metadata.Name
	}
	return o.Kind + "/" + o.Metadata.Namespace + "/" + o.Metadata.Name
}

// decodeObjects reads kubectl's -o json: a List, or one object.
func decodeObjects(b []byte) ([]Object, error) {
	var list struct {
		Kind  string   `json:"kind"`
		Items []Object `json:"items"`
	}
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf("decode objects: %w", err)
	}
	if list.Items != nil || strings.HasSuffix(list.Kind, "List") {
		return list.Items, nil
	}
	var one Object
	if err := json.Unmarshal(b, &one); err != nil {
		return nil, fmt.Errorf("decode object: %w", err)
	}
	return []Object{one}, nil
}

// Event is one change a watch reports.
type Event struct {
	Type   string `json:"type"` // ADDED, MODIFIED, DELETED
	Object Object `json:"object"`
}

// Watch lists, then follows, the objects of resource the selector picks,
// calling fn for each (the existing ones come as ADDED). It returns when
// the stream ends or ctx does; callers reconnect.
func (c Client) Watch(ctx context.Context, resource string, s Selector, fn func(Event)) error {
	if err := s.check(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := decodeEvents(pr, fn)
		if err != nil {
			cancel() // garbage on the stream: stop sax k, which may block writing
		}
		pr.Close()
		done <- err
	}()
	args := append([]string{"get", resource, "--watch", "--output-watch-events", "--output", "json"}, s.Args()...)
	runErr := c.Run(ctx, args, nil, pw)
	pw.Close()
	if decErr := <-done; decErr != nil {
		return decErr
	}
	return runErr
}

// decodeEvents reads a stream of watch events until it ends.
func decodeEvents(r io.Reader, fn func(Event)) error {
	dec := json.NewDecoder(r)
	for {
		var e Event
		err := dec.Decode(&e)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("decode watch event: %w", err)
		}
		fn(e)
	}
}
