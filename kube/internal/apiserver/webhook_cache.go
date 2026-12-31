package apiserver

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	celplugin "k8s.io/apiserver/pkg/admission/plugin/cel"
	"k8s.io/apiserver/pkg/admission/plugin/webhook/matchconditions"
	"k8s.io/apiserver/pkg/cel/environment"

	"github.com/asc/sax/kube/internal/store"
)

// webhookRetry is the pause before the cache lists again, after its
// watch broke.
const webhookRetry = time.Second

// webhook is a configured webhook, ready to match requests: its
// selectors parsed and its matchConditions compiled.
type webhook struct {
	spec     webhookSpec
	config   string // its configuration's name
	mutating bool
	nsSel    labels.Selector
	objSel   labels.Selector
	// conditions is nil without matchConditions
	conditions matchconditions.Matcher
}

func (h *webhook) timeout() time.Duration {
	if h.spec.TimeoutSeconds == nil {
		return time.Duration(webhookDefaultTimeout) * time.Second
	}
	return time.Duration(*h.spec.TimeoutSeconds) * time.Second
}

func (h *webhook) failOpen() bool {
	return h.spec.FailurePolicy != nil && *h.spec.FailurePolicy == admissionregistrationv1.Ignore
}

func (h *webhook) reinvocable() bool {
	return h.spec.ReinvocationPolicy != nil && *h.spec.ReinvocationPolicy == admissionregistrationv1.IfNeededReinvocationPolicy
}

// compileWebhook makes a stored webhook ready to match.
func compileWebhook(config string, spec webhookSpec, mutating bool) (*webhook, error) {
	h := &webhook{spec: spec, config: config, mutating: mutating, nsSel: labels.Everything(), objSel: labels.Everything()}
	var err error
	if spec.NamespaceSelector != nil {
		if h.nsSel, err = metav1.LabelSelectorAsSelector(spec.NamespaceSelector); err != nil {
			return nil, fmt.Errorf("webhook %s: namespaceSelector: %w", spec.Name, err)
		}
	}
	if spec.ObjectSelector != nil {
		if h.objSel, err = metav1.LabelSelectorAsSelector(spec.ObjectSelector); err != nil {
			return nil, fmt.Errorf("webhook %s: objectSelector: %w", spec.Name, err)
		}
	}
	if len(spec.MatchConditions) > 0 {
		exprs := make([]celplugin.ExpressionAccessor, len(spec.MatchConditions))
		for i, c := range spec.MatchConditions {
			exprs[i] = &matchconditions.MatchCondition{Name: c.Name, Expression: c.Expression}
		}
		typ := "validate"
		if mutating {
			typ = "admit"
		}
		filter := celplugin.NewConditionCompiler(webhookCELEnv()).CompileCondition(exprs,
			celplugin.OptionalVariableDeclarations{HasAuthorizer: true}, environment.StoredExpressions)
		h.conditions = matchconditions.NewMatcher(filter, spec.FailurePolicy, "webhook", typ, spec.Name)
	}
	return h, nil
}

// webhookCache holds the webhook configurations, kept from the store's
// watch, so that a write reads no store to find its webhooks.
type webhookCache struct {
	s    *Server
	logf func(string, ...any)
	mu   sync.RWMutex
	// objs are the configurations by plural, then name
	objs map[string]map[string]runtime.Object
	// mutating and validating are the webhooks in Kubernetes' order: by
	// configuration name, then as listed
	mutating, validating []*webhook
}

var webhookPlurals = []string{"mutatingwebhookconfigurations", "validatingwebhookconfigurations"}

func newWebhookCache(s *Server, logf func(string, ...any)) *webhookCache {
	return &webhookCache{s: s, logf: logf, objs: map[string]map[string]runtime.Object{}}
}

func (c *webhookCache) res(plural string) *resource {
	return c.s.byGV[admissionregistrationv1.SchemeGroupVersion][plural]
}

// list fills plural's configurations from the store, and is the revision
// it read at.
func (c *webhookCache) list(plural string) (int64, error) {
	res := c.res(plural)
	l, err := c.s.st.List(res.prefix(""), store.ListOptions{})
	if err != nil {
		return 0, fmt.Errorf("admission webhooks: list %s: %w", plural, err)
	}
	objs := map[string]runtime.Object{}
	for _, kv := range l.Items {
		obj, err := res.decodeStored(kv)
		if err != nil {
			c.logf("admission webhooks: %v", err)
			continue
		}
		objs[strings.TrimPrefix(kv.Key, res.prefix(""))] = obj
	}
	c.mu.Lock()
	c.objs[plural] = objs
	c.rebuild()
	c.mu.Unlock()
	return l.Revision, nil
}

// follow keeps plural's configurations current from rev until ctx ends.
func (c *webhookCache) follow(ctx context.Context, plural string, rev int64) {
	for ctx.Err() == nil {
		if err := c.watch(ctx, plural, rev); err != nil && ctx.Err() == nil {
			c.logf("admission webhooks: watch %s: %v", plural, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(webhookRetry):
		}
		var err error
		if rev, err = c.list(plural); err != nil {
			c.logf("%v", err)
		}
	}
}

func (c *webhookCache) watch(ctx context.Context, plural string, rev int64) error {
	res := c.res(plural)
	events, err := c.s.st.Watch(ctx, res.prefix(""), rev)
	if err != nil {
		return err
	}
	for ev := range events {
		if ev.Err != nil {
			return ev.Err
		}
		c.apply(plural, res, ev)
	}
	return nil
}

func (c *webhookCache) apply(plural string, res *resource, ev store.Event) {
	name := strings.TrimPrefix(ev.KV.Key, res.prefix(""))
	var obj runtime.Object
	if ev.Type != store.Deleted {
		var err error
		if obj, err = res.decodeStored(ev.KV); err != nil {
			c.logf("admission webhooks: %v", err)
			return
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	objs := maps.Clone(c.objs[plural])
	if objs == nil {
		objs = map[string]runtime.Object{}
	}
	if obj == nil {
		delete(objs, name)
	} else {
		objs[name] = obj
	}
	c.objs[plural] = objs
	c.rebuild()
}

// rebuild remakes the webhook lists from objs; with mu held. A webhook
// that won't compile (which validation prevents) is logged and left out.
func (c *webhookCache) rebuild() {
	var mut, val []*webhook
	add := func(list []*webhook, config string, spec webhookSpec, mutating bool) []*webhook {
		h, err := compileWebhook(config, spec, mutating)
		if err != nil {
			c.logf("admission webhooks: %s: %v", config, err)
			return list
		}
		return append(list, h)
	}
	m := c.objs["mutatingwebhookconfigurations"]
	for _, name := range slices.Sorted(maps.Keys(m)) {
		cfg := m[name].(*admissionregistrationv1.MutatingWebhookConfiguration)
		for i := range cfg.Webhooks {
			mut = add(mut, name, mutatingSpec(&cfg.Webhooks[i]), true)
		}
	}
	v := c.objs["validatingwebhookconfigurations"]
	for _, name := range slices.Sorted(maps.Keys(v)) {
		cfg := v[name].(*admissionregistrationv1.ValidatingWebhookConfiguration)
		for i := range cfg.Webhooks {
			val = add(val, name, validatingSpec(&cfg.Webhooks[i]), false)
		}
	}
	c.mutating, c.validating = mut, val
}

// hooks is the mutating and validating webhooks now; the slices are
// never changed after, only replaced.
func (c *webhookCache) hooks() (mutating, validating []*webhook) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.mutating, c.validating
}
