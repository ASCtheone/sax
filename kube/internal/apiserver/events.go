package apiserver

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	"k8s.io/apimachinery/pkg/api/validation/path"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/duration"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// Events, as Kubernetes serves them: core/v1's and events.k8s.io/v1's are
// one kind, stored once (as core/v1, at /registry/events/), each version
// read and written through the other with upstream's field mapping
// (pkg/apis/events/v1's conversion). core/v1 registers first: kubectl's
// "events" and "ev" are its.
func init() {
	register(coreEvents)
	register(eventsV1)
	storageConverters[reflect.TypeOf(&eventsv1.Event{})] = func(obj runtime.Object) runtime.Object {
		return eventToCore(obj.(*eventsv1.Event))
	}
}

// eventsPrefix is where events of both versions are stored.
const eventsPrefix = "/registry/events/"

func coreEvents() *resource {
	return &resource{
		gvk:    corev1.SchemeGroupVersion.WithKind("Event"),
		plural: "events", singular: "event", namespaced: true, shortNames: []string{"ev"},
		newObj: func() runtime.Object { return &corev1.Event{} },
		// core/v1's names are only path segments, as Kubernetes checks them
		validName: path.ValidatePathSegmentName,
		prepare:   func(runtime.Object, runtime.Object) {},
		validate: func(obj, old runtime.Object) field.ErrorList {
			return validateEvent(obj.(*corev1.Event), oldCoreEvent(old), false)
		},
		fields:  func(obj runtime.Object) fields.Set { return coreEventFields(obj.(*corev1.Event)) },
		columns: eventColumns, noName: true, noAge: true,
		cellsAt: func(obj runtime.Object, now time.Time) []any { return eventCells(obj.(*corev1.Event), now) },
	}
}

func eventsV1() *resource {
	return &resource{
		gvk:    eventsv1.SchemeGroupVersion.WithKind("Event"),
		plural: "events", singular: "event", namespaced: true, shortNames: []string{"ev"},
		newObj:        func() runtime.Object { return &eventsv1.Event{} },
		validName:     apivalidation.NameIsDNSSubdomain,
		storagePrefix: eventsPrefix,
		fromStorage: func(data []byte) (runtime.Object, error) {
			var e corev1.Event
			if err := json.Unmarshal(data, &e); err != nil {
				return nil, err
			}
			return eventToV1(&e), nil
		},
		prepare: func(runtime.Object, runtime.Object) {},
		validate: func(obj, old runtime.Object) field.ErrorList {
			var o *corev1.Event
			if old != nil {
				o = eventToCore(old.(*eventsv1.Event))
			}
			return validateEvent(eventToCore(obj.(*eventsv1.Event)), o, true)
		},
		fields:  func(obj runtime.Object) fields.Set { return v1EventFields(eventToCore(obj.(*eventsv1.Event))) },
		columns: eventColumns, noName: true, noAge: true,
		cellsAt: func(obj runtime.Object, now time.Time) []any {
			return eventCells(eventToCore(obj.(*eventsv1.Event)), now)
		},
	}
}

func oldCoreEvent(old runtime.Object) *corev1.Event {
	if old == nil {
		return nil
	}
	return old.(*corev1.Event)
}

// eventToV1 is e in events.k8s.io/v1.
func eventToV1(e *corev1.Event) *eventsv1.Event {
	out := &eventsv1.Event{
		ObjectMeta: *e.ObjectMeta.DeepCopy(), EventTime: e.EventTime,
		ReportingController: e.ReportingController, ReportingInstance: e.ReportingInstance,
		Action: e.Action, Reason: e.Reason, Regarding: e.InvolvedObject, Note: e.Message, Type: e.Type,
		DeprecatedSource: e.Source, DeprecatedFirstTimestamp: e.FirstTimestamp,
		DeprecatedLastTimestamp: e.LastTimestamp, DeprecatedCount: e.Count,
	}
	out.SetGroupVersionKind(eventsv1.SchemeGroupVersion.WithKind("Event"))
	if e.Related != nil {
		r := *e.Related
		out.Related = &r
	}
	if e.Series != nil {
		out.Series = &eventsv1.EventSeries{Count: e.Series.Count, LastObservedTime: e.Series.LastObservedTime}
	}
	return out
}

// eventToCore is e in core/v1, as it is stored.
func eventToCore(e *eventsv1.Event) *corev1.Event {
	out := &corev1.Event{
		ObjectMeta: *e.ObjectMeta.DeepCopy(), EventTime: e.EventTime,
		ReportingController: e.ReportingController, ReportingInstance: e.ReportingInstance,
		Action: e.Action, Reason: e.Reason, InvolvedObject: e.Regarding, Message: e.Note, Type: e.Type,
		Source: e.DeprecatedSource, FirstTimestamp: e.DeprecatedFirstTimestamp,
		LastTimestamp: e.DeprecatedLastTimestamp, Count: e.DeprecatedCount,
	}
	out.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("Event"))
	if e.Related != nil {
		r := *e.Related
		out.Related = &r
	}
	if e.Series != nil {
		out.Series = &corev1.EventSeries{Count: e.Series.Count, LastObservedTime: e.Series.LastObservedTime}
	}
	return out
}

// coreEventFields are core/v1's selectable fields, as Kubernetes'.
func coreEventFields(e *corev1.Event) fields.Set {
	source := e.Source.Component
	if source == "" {
		source = e.ReportingController
	}
	o := e.InvolvedObject
	return fields.Set{
		"involvedObject.kind": o.Kind, "involvedObject.namespace": o.Namespace, "involvedObject.name": o.Name,
		"involvedObject.uid": string(o.UID), "involvedObject.apiVersion": o.APIVersion,
		"involvedObject.resourceVersion": o.ResourceVersion, "involvedObject.fieldPath": o.FieldPath,
		"reason": e.Reason, "reportingComponent": e.ReportingController, "source": source, "type": e.Type,
	}
}

// v1EventFields are events.k8s.io/v1's: regarding.* for involvedObject.*,
// reportingController for reportingComponent (upstream's field label
// conversion), and no source.
func v1EventFields(e *corev1.Event) fields.Set {
	set := fields.Set{"reason": e.Reason, "reportingController": e.ReportingController, "type": e.Type}
	for k, v := range coreEventFields(e) {
		if rest, ok := strings.CutPrefix(k, "involvedObject."); ok {
			set["regarding."+rest] = v
		}
	}
	return set
}

// eventColumns are kubectl get events', as Kubernetes' (the wide ones at
// priority 1).
var eventColumns = []metav1.TableColumnDefinition{
	{Name: "Last Seen", Type: "string", Description: "When the event was last seen."},
	{Name: "Type", Type: "string", Description: "Normal or Warning."},
	{Name: "Reason", Type: "string", Description: "Why the event was emitted."},
	{Name: "Object", Type: "string", Description: "The object the event is about."},
	{Name: "Subobject", Type: "string", Priority: 1, Description: "The part of the object the event is about."},
	{Name: "Source", Type: "string", Priority: 1, Description: "Who emitted the event."},
	{Name: "Message", Type: "string", Description: "What happened."},
	{Name: "First Seen", Type: "string", Priority: 1, Description: "When the event was first seen."},
	{Name: "Count", Type: "integer", Priority: 1, Description: "How many times it was seen."},
	{Name: "Name", Type: "string", Priority: 1, Format: "name", Description: metav1.ObjectMeta{}.SwaggerDoc()["name"]},
}

// eventCells is e's row, as Kubernetes' printEvent makes it.
func eventCells(e *corev1.Event, now time.Time) []any {
	first := since(e.FirstTimestamp.Time, now)
	if e.FirstTimestamp.IsZero() {
		first = since(e.EventTime.Time, now)
	}
	last := first
	if !e.LastTimestamp.IsZero() {
		last = since(e.LastTimestamp.Time, now)
	}
	count := e.Count
	if e.Series != nil {
		last, count = since(e.Series.LastObservedTime.Time, now), e.Series.Count
	} else if count == 0 { // a singleton, in the new API
		count = 1
	}
	target := strings.ToLower(e.InvolvedObject.Kind)
	if e.InvolvedObject.Name != "" {
		target += "/" + e.InvolvedObject.Name
	}
	return []any{last, e.Type, e.Reason, target, e.InvolvedObject.FieldPath, eventSource(e),
		strings.TrimSpace(e.Message), first, int64(count), e.Name}
}

func since(t time.Time, now time.Time) string {
	if t.IsZero() {
		return "<unknown>"
	}
	return duration.HumanDuration(now.Sub(t))
}

// eventSource is "component, instance".
func eventSource(e *corev1.Event) string {
	component, instance := firstNonEmpty(e.Source.Component, e.ReportingController), firstNonEmpty(e.Source.Host, e.ReportingInstance)
	switch {
	case component == "":
		return ""
	case instance == "":
		return component
	}
	return fmt.Sprintf("%s, %s", component, instance)
}

// firstNonEmpty is the first of a and b that isn't empty.
func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// lastSeen is when e was last seen: what its time to live counts from.
func lastSeen(e *corev1.Event) time.Time {
	t := e.CreationTimestamp.Time
	for _, c := range []time.Time{e.FirstTimestamp.Time, e.LastTimestamp.Time, e.EventTime.Time} {
		if c.After(t) {
			t = c
		}
	}
	if e.Series != nil && e.Series.LastObservedTime.After(t) {
		t = e.Series.LastObservedTime.Time
	}
	return t
}
