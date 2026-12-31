package apiserver

import (
	"bytes"
	"encoding/json"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// Kubernetes' limits on an event's fields (pkg/apis/core/validation).
const (
	eventReportingInstanceLimit = 128
	eventActionLimit            = 128
	eventReasonLimit            = 128
	eventNoteLimit              = 1024
)

// validateEvent checks e as Kubernetes' ValidateEventCreate and
// ValidateEventUpdate (old non-nil) do: every event passes the legacy
// checks; strict (events.k8s.io/v1) adds the new API's.
func validateEvent(e, old *corev1.Event, strict bool) field.ErrorList {
	errs := legacyValidateEvent(e, strict)
	if !strict {
		return errs
	}
	if old == nil {
		return append(errs, strictEventCreate(e)...)
	}
	if !jsonEqual(e.Series, old.Series) {
		errs = append(errs, validateEventSeries(e)...)
	}
	return append(errs, immutableEventFields(e, old)...)
}

// legacyValidateEvent is Kubernetes' legacyValidateEvent: an old event
// (no eventTime) must be in its object's namespace; a new one must say
// who reported it, and why.
func legacyValidateEvent(e *corev1.Event, strict bool) field.ErrorList {
	var errs field.ErrorList
	involvedNS := field.NewPath("involvedObject", "namespace")
	if e.EventTime.IsZero() {
		if ns := e.InvolvedObject.Namespace; (ns == "" && e.Namespace != "" && e.Namespace != metav1.NamespaceDefault) || (ns != "" && ns != e.Namespace) {
			errs = append(errs, field.Invalid(involvedNS, ns, "does not match event.namespace"))
		}
	} else {
		if e.InvolvedObject.Namespace == "" && e.Namespace != metav1.NamespaceDefault && e.Namespace != metav1.NamespaceSystem {
			errs = append(errs, field.Invalid(involvedNS, e.InvolvedObject.Namespace, "does not match event.namespace"))
		}
		errs = append(errs, newEventFields(e, strict)...)
	}
	for _, msg := range validation.IsDNS1123Subdomain(e.Namespace) {
		errs = append(errs, field.Invalid(field.NewPath("namespace"), e.Namespace, msg))
	}
	return errs
}

// newEventFields checks what an event with an eventTime must have.
func newEventFields(e *corev1.Event, strict bool) field.ErrorList {
	var errs field.ErrorList
	controller := field.NewPath("reportingComponent")
	if strict {
		controller = field.NewPath("reportingController")
	}
	if e.ReportingController == "" {
		errs = append(errs, field.Required(controller, ""))
	}
	for _, msg := range validation.IsQualifiedName(e.ReportingController) {
		errs = append(errs, field.Invalid(controller, e.ReportingController, msg))
	}
	errs = append(errs, requiredWithin(field.NewPath("reportingInstance"), e.ReportingInstance, eventReportingInstanceLimit)...)
	errs = append(errs, requiredWithin(field.NewPath("action"), e.Action, eventActionLimit)...)
	errs = append(errs, requiredWithin(field.NewPath("reason"), e.Reason, eventReasonLimit)...)
	if len(e.Message) > eventNoteLimit {
		errs = append(errs, field.Invalid(field.NewPath("message"), "", fmt.Sprintf("can have at most %v characters", eventNoteLimit)))
	}
	return errs
}

// requiredWithin: v is set, and at most limit long.
func requiredWithin(p *field.Path, v string, limit int) field.ErrorList {
	if v == "" {
		return field.ErrorList{field.Required(p, "")}
	}
	if len(v) > limit {
		return field.ErrorList{field.Invalid(p, "", fmt.Sprintf("can have at most %v characters", limit))}
	}
	return nil
}

// strictEventCreate is what events.k8s.io/v1 adds on create: an
// eventTime, a type, and none of the deprecated fields.
func strictEventCreate(e *corev1.Event) field.ErrorList {
	errs := validateEventSeries(e)
	if e.EventTime.IsZero() {
		errs = append(errs, field.Required(field.NewPath("eventTime"), ""))
	}
	if e.Type != corev1.EventTypeNormal && e.Type != corev1.EventTypeWarning {
		errs = append(errs, field.Invalid(field.NewPath("type"), "", fmt.Sprintf("has invalid value: %v", e.Type)))
	}
	unset := func(name string, set bool) {
		if set {
			errs = append(errs, field.Invalid(field.NewPath(name), "", "needs to be unset"))
		}
	}
	unset("deprecatedFirstTimestamp", !e.FirstTimestamp.IsZero())
	unset("deprecatedLastTimestamp", !e.LastTimestamp.IsZero())
	unset("deprecatedCount", e.Count != 0)
	unset("deprecatedSource", e.Source.Component != "" || e.Source.Host != "")
	return errs
}

func validateEventSeries(e *corev1.Event) field.ErrorList {
	var errs field.ErrorList
	if e.Series == nil {
		return nil
	}
	if e.Series.Count < 2 {
		errs = append(errs, field.Invalid(field.NewPath("series", "count"), "", "should be at least 2"))
	}
	if e.Series.LastObservedTime.IsZero() {
		errs = append(errs, field.Required(field.NewPath("series", "lastObservedTime"), ""))
	}
	return errs
}

// immutableEventFields: through events.k8s.io/v1, only the series (and
// metadata) of an event change.
func immutableEventFields(e, old *corev1.Event) field.ErrorList {
	var errs field.ErrorList
	for _, f := range []struct {
		name     string
		new, old any
	}{
		{"regarding", e.InvolvedObject, old.InvolvedObject}, {"reason", e.Reason, old.Reason},
		{"note", e.Message, old.Message}, {"deprecatedSource", e.Source, old.Source},
		{"deprecatedFirstTimestamp", e.FirstTimestamp, old.FirstTimestamp},
		{"deprecatedLastTimestamp", e.LastTimestamp, old.LastTimestamp},
		{"deprecatedCount", e.Count, old.Count}, {"type", e.Type, old.Type},
		{"eventTime", e.EventTime, old.EventTime}, {"action", e.Action, old.Action},
		{"related", e.Related, old.Related}, {"reportingController", e.ReportingController, old.ReportingController},
		{"reportingInstance", e.ReportingInstance, old.ReportingInstance},
	} {
		if !jsonEqual(f.new, f.old) {
			errs = append(errs, field.Invalid(field.NewPath(f.name), f.new, "field is immutable"))
		}
	}
	return errs
}

// jsonEqual compares as the API does: by JSON (times by their text, not
// their location).
func jsonEqual(a, b any) bool {
	x, errA := json.Marshal(a)
	y, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(x, y)
}
