package apiserver

import (
	"strconv"

	flowcontrolv1 "k8s.io/api/flowcontrol/v1"
	apivalidation "k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation/field"
	kptr "k8s.io/utils/ptr"
)

// API priority and fairness's configuration (flowcontrol.apiserver.k8s.io/v1):
// FlowSchemas and PriorityLevelConfigurations, stored and validated, with
// the mandatory exempt and catch-all objects. sax k doesn't queue
// requests by them yet.
func init() {
	register(flowSchemas)
	register(priorityLevelConfigurations)
	registerInit(func(s *Server) error {
		gv := flowcontrolv1.SchemeGroupVersion
		if err := s.ensureObjects(s.byGV[gv]["prioritylevelconfigurations"], mandatoryPriorityLevels()...); err != nil {
			return err
		}
		return s.ensureObjects(s.byGV[gv]["flowschemas"], mandatoryFlowSchemas()...)
	})
}

// The defaults Kubernetes gives a limited priority level.
const (
	defaultConcurrencyShares = 30
	defaultQueues            = 64
	defaultHandSize          = 8
	defaultQueueLengthLimit  = 50
	maxMatchingPrecedence    = 10000
)

var autoUpdate = map[string]string{flowcontrolv1.AutoUpdateAnnotationKey: "true"}

func mandatoryPriorityLevels() []runtime.Object {
	return []runtime.Object{
		&flowcontrolv1.PriorityLevelConfiguration{
			ObjectMeta: metav1.ObjectMeta{Name: flowcontrolv1.PriorityLevelConfigurationNameExempt, Annotations: autoUpdate},
			Spec: flowcontrolv1.PriorityLevelConfigurationSpec{Type: flowcontrolv1.PriorityLevelEnablementExempt,
				Exempt: &flowcontrolv1.ExemptPriorityLevelConfiguration{NominalConcurrencyShares: kptr.To[int32](0), LendablePercent: kptr.To[int32](0)}}},
		&flowcontrolv1.PriorityLevelConfiguration{
			ObjectMeta: metav1.ObjectMeta{Name: flowcontrolv1.PriorityLevelConfigurationNameCatchAll, Annotations: autoUpdate},
			Spec: flowcontrolv1.PriorityLevelConfigurationSpec{Type: flowcontrolv1.PriorityLevelEnablementLimited,
				Limited: &flowcontrolv1.LimitedPriorityLevelConfiguration{NominalConcurrencyShares: kptr.To[int32](5), LendablePercent: kptr.To[int32](0),
					LimitResponse: flowcontrolv1.LimitResponse{Type: flowcontrolv1.LimitResponseTypeReject}}}},
	}
}

// allRules match every request.
func allRules(subjects ...flowcontrolv1.Subject) []flowcontrolv1.PolicyRulesWithSubjects {
	return []flowcontrolv1.PolicyRulesWithSubjects{{Subjects: subjects,
		ResourceRules: []flowcontrolv1.ResourcePolicyRule{{Verbs: []string{"*"}, APIGroups: []string{"*"}, Resources: []string{"*"},
			ClusterScope: true, Namespaces: []string{"*"}}},
		NonResourceRules: []flowcontrolv1.NonResourcePolicyRule{{Verbs: []string{"*"}, NonResourceURLs: []string{"*"}}}}}
}

func group(name string) flowcontrolv1.Subject {
	return flowcontrolv1.Subject{Kind: flowcontrolv1.SubjectKindGroup, Group: &flowcontrolv1.GroupSubject{Name: name}}
}

func mandatoryFlowSchemas() []runtime.Object {
	return []runtime.Object{
		&flowcontrolv1.FlowSchema{ObjectMeta: metav1.ObjectMeta{Name: flowcontrolv1.FlowSchemaNameExempt, Annotations: autoUpdate},
			Spec: flowcontrolv1.FlowSchemaSpec{MatchingPrecedence: 1,
				PriorityLevelConfiguration: flowcontrolv1.PriorityLevelConfigurationReference{Name: flowcontrolv1.PriorityLevelConfigurationNameExempt},
				Rules:                      allRules(group(GroupMasters))}},
		&flowcontrolv1.FlowSchema{ObjectMeta: metav1.ObjectMeta{Name: flowcontrolv1.FlowSchemaNameCatchAll, Annotations: autoUpdate},
			Spec: flowcontrolv1.FlowSchemaSpec{MatchingPrecedence: maxMatchingPrecedence,
				PriorityLevelConfiguration: flowcontrolv1.PriorityLevelConfigurationReference{Name: flowcontrolv1.PriorityLevelConfigurationNameCatchAll},
				DistinguisherMethod:        &flowcontrolv1.FlowDistinguisherMethod{Type: flowcontrolv1.FlowDistinguisherMethodByUserType},
				Rules:                      allRules(group("system:unauthenticated"), group(GroupAuthenticated))}},
	}
}

var distinguishers = sets.New(flowcontrolv1.FlowDistinguisherMethodByUserType, flowcontrolv1.FlowDistinguisherMethodByNamespaceType)

func flowSchemas() *resource {
	return &resource{
		gvk:    flowcontrolv1.SchemeGroupVersion.WithKind("FlowSchema"),
		plural: "flowschemas", singular: "flowschema",
		newObj:    func() runtime.Object { return &flowcontrolv1.FlowSchema{} },
		validName: apivalidation.NameIsDNSSubdomain,
		status:    true, hasSpec: true,
		prepare:  noPrepare,
		validate: validateFlowSchema,
		columns: []metav1.TableColumnDefinition{
			{Name: "PriorityLevel", Type: "string", Description: "The priority level its requests go to."},
			{Name: "MatchingPrecedence", Type: "string", Description: "Lower matches first."},
			{Name: "DistinguisherMethod", Type: "string", Description: "How its requests are told apart into flows."},
			{Name: "MissingPL", Type: "string", Description: "Whether its priority level is missing."},
		},
		cells: func(obj runtime.Object) []any {
			fs := obj.(*flowcontrolv1.FlowSchema)
			dist := "<none>"
			if fs.Spec.DistinguisherMethod != nil {
				dist = string(fs.Spec.DistinguisherMethod.Type)
			}
			missing := "?"
			for _, c := range fs.Status.Conditions {
				if c.Type == flowcontrolv1.FlowSchemaConditionDangling {
					missing = string(c.Status)
				}
			}
			return []any{fs.Spec.PriorityLevelConfiguration.Name, strconv.Itoa(int(fs.Spec.MatchingPrecedence)), dist, missing}
		},
	}
}

var subjectKinds = sets.New(flowcontrolv1.SubjectKindUser, flowcontrolv1.SubjectKindGroup, flowcontrolv1.SubjectKindServiceAccount)

func validateFlowSchema(obj, _ runtime.Object) field.ErrorList {
	sp := obj.(*flowcontrolv1.FlowSchema).Spec
	var errs field.ErrorList
	if p := sp.MatchingPrecedence; p <= 0 || p > maxMatchingPrecedence {
		errs = append(errs, field.Invalid(specPath.Child("matchingPrecedence"), p, "must be between 1 and 10000, inclusive"))
	}
	errs = append(errs, required(sp.PriorityLevelConfiguration.Name, specPath.Child("priorityLevelConfiguration", "name"))...)
	if d := sp.DistinguisherMethod; d != nil && !distinguishers.Has(d.Type) {
		errs = append(errs, field.NotSupported(specPath.Child("distinguisherMethod", "type"), d.Type, sets.List(distinguishers)))
	}
	for i, r := range sp.Rules {
		rp := specPath.Child("rules").Index(i)
		if len(r.Subjects) == 0 {
			errs = append(errs, field.Required(rp.Child("subjects"), "subjects must contain at least one value"))
		}
		if len(r.ResourceRules) == 0 && len(r.NonResourceRules) == 0 {
			errs = append(errs, field.Required(rp, "at least one of resourceRules and nonResourceRules has to be non-empty"))
		}
		for j, s := range r.Subjects {
			errs = append(errs, validateFlowSubject(s, rp.Child("subjects").Index(j))...)
		}
		for j, rr := range r.ResourceRules {
			p := rp.Child("resourceRules").Index(j)
			for name, v := range map[string][]string{"verbs": rr.Verbs, "apiGroups": rr.APIGroups, "resources": rr.Resources} {
				if len(v) == 0 {
					errs = append(errs, field.Required(p.Child(name), name+" must contain at least one value"))
				}
			}
			if len(rr.Namespaces) == 0 && !rr.ClusterScope {
				errs = append(errs, field.Required(p.Child("namespaces"), "resource rules that are not cluster scoped must supply at least one namespace"))
			}
		}
		for j, nr := range r.NonResourceRules {
			p := rp.Child("nonResourceRules").Index(j)
			if len(nr.Verbs) == 0 || len(nr.NonResourceURLs) == 0 {
				errs = append(errs, field.Required(p, "verbs and nonResourceURLs must contain at least one value"))
			}
		}
	}
	return errs
}

func validateFlowSubject(s flowcontrolv1.Subject, p *field.Path) field.ErrorList {
	switch s.Kind {
	case flowcontrolv1.SubjectKindUser:
		if s.User == nil {
			return field.ErrorList{field.Required(p.Child("user"), "user is required when subject kind is 'User'")}
		}
		return required(s.User.Name, p.Child("user", "name"))
	case flowcontrolv1.SubjectKindGroup:
		if s.Group == nil {
			return field.ErrorList{field.Required(p.Child("group"), "group is required when subject kind is 'Group'")}
		}
		return required(s.Group.Name, p.Child("group", "name"))
	case flowcontrolv1.SubjectKindServiceAccount:
		if s.ServiceAccount == nil {
			return field.ErrorList{field.Required(p.Child("serviceAccount"), "serviceAccount is required when subject kind is 'ServiceAccount'")}
		}
		return append(required(s.ServiceAccount.Name, p.Child("serviceAccount", "name")), required(s.ServiceAccount.Namespace, p.Child("serviceAccount", "namespace"))...)
	}
	return field.ErrorList{field.NotSupported(p.Child("kind"), s.Kind, sets.List(subjectKinds))}
}

func priorityLevelConfigurations() *resource {
	return &resource{
		gvk:    flowcontrolv1.SchemeGroupVersion.WithKind("PriorityLevelConfiguration"),
		plural: "prioritylevelconfigurations", singular: "prioritylevelconfiguration",
		newObj:    func() runtime.Object { return &flowcontrolv1.PriorityLevelConfiguration{} },
		validName: apivalidation.NameIsDNSSubdomain,
		status:    true, hasSpec: true,
		prepare: func(obj, _ runtime.Object) {
			defaultPriorityLevel(&obj.(*flowcontrolv1.PriorityLevelConfiguration).Spec)
		},
		validate: validatePriorityLevel,
		columns: []metav1.TableColumnDefinition{
			{Name: "Type", Type: "string", Description: "Exempt or Limited."},
			{Name: "NominalConcurrencyShares", Type: "string", Description: "Its share of the server's concurrency."},
			{Name: "Queues", Type: "string", Description: "Its queues."},
			{Name: "HandSize", Type: "string", Description: "Queues each flow is shuffled into."},
			{Name: "QueueLengthLimit", Type: "string", Description: "Requests a queue holds."},
		},
		cells: priorityLevelCells,
	}
}

func priorityLevelCells(obj runtime.Object) []any {
	sp := obj.(*flowcontrolv1.PriorityLevelConfiguration).Spec
	shares, queues, hand, length := "<none>", "<none>", "<none>", "<none>"
	if l := sp.Limited; l != nil {
		shares = strconv.Itoa(int(deref(l.NominalConcurrencyShares)))
		if q := l.LimitResponse.Queuing; q != nil {
			queues, hand, length = strconv.Itoa(int(q.Queues)), strconv.Itoa(int(q.HandSize)), strconv.Itoa(int(q.QueueLengthLimit))
		}
	}
	return []any{string(sp.Type), shares, queues, hand, length}
}

// defaultPriorityLevel sets Kubernetes' defaults for a limited level.
func defaultPriorityLevel(sp *flowcontrolv1.PriorityLevelConfigurationSpec) {
	if l := sp.Limited; l != nil {
		if l.NominalConcurrencyShares == nil {
			l.NominalConcurrencyShares = kptr.To[int32](defaultConcurrencyShares)
		}
		if l.LendablePercent == nil {
			l.LendablePercent = kptr.To[int32](0)
		}
		if q := l.LimitResponse.Queuing; q != nil {
			for _, d := range []struct {
				v   *int32
				def int32
			}{{&q.Queues, defaultQueues}, {&q.HandSize, defaultHandSize}, {&q.QueueLengthLimit, defaultQueueLengthLimit}} {
				if *d.v == 0 {
					*d.v = d.def
				}
			}
		}
	}
	if e := sp.Exempt; e != nil {
		if e.NominalConcurrencyShares == nil {
			e.NominalConcurrencyShares = kptr.To[int32](0)
		}
		if e.LendablePercent == nil {
			e.LendablePercent = kptr.To[int32](0)
		}
	}
}

func validatePriorityLevel(obj, _ runtime.Object) field.ErrorList {
	sp := obj.(*flowcontrolv1.PriorityLevelConfiguration).Spec
	var errs field.ErrorList
	percent := func(v *int32, p *field.Path) {
		if v != nil && (*v < 0 || *v > 100) {
			errs = append(errs, field.Invalid(p, *v, "must be between 0 and 100, inclusive"))
		}
	}
	switch sp.Type {
	case flowcontrolv1.PriorityLevelEnablementExempt:
		if sp.Limited != nil {
			errs = append(errs, field.Forbidden(specPath.Child("limited"), "must be nil if the type is not Limited"))
		}
		if e := sp.Exempt; e != nil {
			percent(e.LendablePercent, specPath.Child("exempt", "lendablePercent"))
		}
	case flowcontrolv1.PriorityLevelEnablementLimited:
		l := sp.Limited
		if l == nil {
			return append(errs, field.Required(specPath.Child("limited"), "must not be empty when type is Limited"))
		}
		if sp.Exempt != nil {
			errs = append(errs, field.Forbidden(specPath.Child("exempt"), "must be nil if the type is Limited"))
		}
		lp := specPath.Child("limited")
		if s := l.NominalConcurrencyShares; s != nil && *s < 0 {
			errs = append(errs, field.Invalid(lp.Child("nominalConcurrencyShares"), *s, "must be a non-negative integer"))
		}
		percent(l.LendablePercent, lp.Child("lendablePercent"))
		errs = append(errs, validateLimitResponse(l.LimitResponse, lp.Child("limitResponse"))...)
	default:
		errs = append(errs, field.NotSupported(specPath.Child("type"), sp.Type,
			[]flowcontrolv1.PriorityLevelEnablement{flowcontrolv1.PriorityLevelEnablementExempt, flowcontrolv1.PriorityLevelEnablementLimited}))
	}
	return errs
}

func validateLimitResponse(r flowcontrolv1.LimitResponse, p *field.Path) field.ErrorList {
	switch r.Type {
	case flowcontrolv1.LimitResponseTypeReject:
		if r.Queuing != nil {
			return field.ErrorList{field.Forbidden(p.Child("queuing"), "must be nil if limited.limitResponse.type is not Limited")}
		}
	case flowcontrolv1.LimitResponseTypeQueue:
		q := r.Queuing
		if q == nil {
			return field.ErrorList{field.Required(p.Child("queuing"), "must not be empty if limited.limitResponse.type is Limited")}
		}
		qp := p.Child("queuing")
		var errs field.ErrorList
		if q.Queues <= 0 || q.Queues > 512 {
			errs = append(errs, field.Invalid(qp.Child("queues"), q.Queues, "must be between 1 and 512, inclusive"))
		}
		if q.HandSize <= 0 || q.HandSize > q.Queues {
			errs = append(errs, field.Invalid(qp.Child("handSize"), q.HandSize, "must be positive and no more than queues"))
		}
		if q.QueueLengthLimit <= 0 {
			errs = append(errs, field.Invalid(qp.Child("queueLengthLimit"), q.QueueLengthLimit, "must be positive"))
		}
		return errs
	default:
		return field.ErrorList{field.NotSupported(p.Child("type"), r.Type,
			[]flowcontrolv1.LimitResponseType{flowcontrolv1.LimitResponseTypeQueue, flowcontrolv1.LimitResponseTypeReject})}
	}
	return nil
}
