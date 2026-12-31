package apiserver

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/asc/sax/kube/internal/store"
)

func (s *Server) get(w http.ResponseWriter, r *http.Request, t target) {
	kv, err := s.st.Get(t.res.key(t.ns, t.name))
	if err != nil {
		writeStatus(w, storeErr(t, t.name, err))
		return
	}
	obj, err := t.res.decodeStored(kv)
	if err != nil {
		writeStatus(w, err)
		return
	}
	s.writeObject(w, r, t.res, http.StatusOK, obj)
}

// selector is a request's label and field selectors.
type selector struct {
	labels labels.Selector
	fields fields.Selector
	res    *resource
}

// fieldsOf is obj's fields a fieldSelector can use: its name and
// namespace, and the resource's own.
func fieldsOf(res *resource, obj runtime.Object) fields.Set {
	m, err := meta.Accessor(obj)
	if err != nil {
		return fields.Set{}
	}
	set := fields.Set{"metadata.name": m.GetName(), "metadata.namespace": m.GetNamespace()}
	if res.fields != nil {
		for k, v := range res.fields(obj) {
			set[k] = v
		}
	}
	return set
}

func parseSelector(q url.Values, res *resource) (selector, error) {
	selectable := fieldsOf(res, res.newObj())
	ls, err := labels.Parse(q.Get("labelSelector"))
	if err != nil {
		return selector{}, apierrors.NewBadRequest("labelSelector: " + err.Error())
	}
	fs, err := fields.ParseSelector(q.Get("fieldSelector"))
	if err != nil {
		return selector{}, apierrors.NewBadRequest("fieldSelector: " + err.Error())
	}
	for _, req := range fs.Requirements() {
		if _, ok := selectable[req.Field]; !ok {
			return selector{}, apierrors.NewBadRequest(fmt.Sprintf("field label not supported: %s", req.Field))
		}
	}
	return selector{labels: ls, fields: fs, res: res}, nil
}

func (sel selector) matches(obj runtime.Object) bool {
	m, err := meta.Accessor(obj)
	if err != nil {
		return false
	}
	return sel.labels.Matches(labels.Set(m.GetLabels())) && sel.fields.Matches(fieldsOf(sel.res, obj))
}

func (sel selector) empty() bool { return sel.labels.Empty() && sel.fields.Empty() }

// continueToken is a list's continue parameter: where the next page
// starts, at the first page's revision.
type continueToken struct {
	Revision int64  `json:"rv"`
	After    string `json:"start"`
}

func (c continueToken) encode() string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeContinue(s string) (continueToken, error) {
	var c continueToken
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err == nil {
		err = json.Unmarshal(b, &c)
	}
	// revision -1: an inconsistent token, listing at the current revision
	if err != nil || c.Revision == 0 || c.Revision < -1 || c.After == "" {
		return continueToken{}, apierrors.NewBadRequest("invalid continue token")
	}
	return c, nil
}

// listPage is a list's objects and where it stopped.
type listPage struct {
	items    []runtime.Object
	revision int64
	cont     string // the next page's token, if there is one
	// remaining is how many objects follow the page, with a token and
	// no selector
	remaining *int64
}

// collect lists t's objects matching sel, at revision rev (0: now) after
// key after, up to limit (0: all).
func (s *Server) collect(t target, sel selector, rev int64, after string, limit int) (listPage, error) {
	pageSize := 500
	if limit > 0 && sel.empty() {
		pageSize = limit
	}
	var p listPage
	for {
		res, err := s.st.List(t.res.prefix(t.ns), store.ListOptions{Revision: rev, Limit: pageSize, After: after})
		if err != nil {
			return listPage{}, storeErr(t, "", err)
		}
		rev, p.revision = res.Revision, res.Revision
		for i, kv := range res.Items {
			obj, err := t.res.decodeStored(kv)
			if err != nil {
				return listPage{}, apierrors.NewInternalError(err)
			}
			if !sel.matches(obj) {
				continue
			}
			p.items = append(p.items, obj)
			if limit > 0 && len(p.items) == limit {
				if i < len(res.Items)-1 || res.More {
					p.cont = continueToken{Revision: rev, After: kv.Key}.encode()
					if sel.empty() {
						n := int64(len(res.Items)-1-i) + res.Remaining
						p.remaining = &n
					}
				}
				return p, nil
			}
		}
		if !res.More {
			return p, nil
		}
		after = res.Items[len(res.Items)-1].Key
	}
}

func (s *Server) list(w http.ResponseWriter, r *http.Request, t target) {
	page, err := s.listRequest(r, t)
	if err != nil {
		writeStatus(w, err)
		return
	}
	lm := metav1.ListMeta{ResourceVersion: strconv.FormatInt(page.revision, 10), Continue: page.cont, RemainingItemCount: page.remaining}
	if wantsTable(r) {
		tbl, err := s.table(t.res, page.items, r.URL.Query().Get("includeObject"), true)
		if err != nil {
			writeStatus(w, err)
			return
		}
		tbl.ListMeta = lm
		writeJSON(w, http.StatusOK, tbl)
		return
	}
	if wantsMetadata(r) {
		l, err := partialMetadataList(page.items, lm)
		if err != nil {
			writeStatus(w, apierrors.NewInternalError(err))
			return
		}
		writeJSON(w, http.StatusOK, l)
		return
	}
	items := make([]json.RawMessage, 0, len(page.items))
	for _, obj := range page.items {
		b, err := json.Marshal(obj)
		if err != nil {
			writeStatus(w, apierrors.NewInternalError(err))
			return
		}
		items = append(items, b)
	}
	writeJSON(w, http.StatusOK, struct {
		metav1.TypeMeta `json:",inline"`
		Metadata        metav1.ListMeta   `json:"metadata"`
		Items           []json.RawMessage `json:"items"`
	}{metav1.TypeMeta{Kind: t.res.gvk.Kind + "List", APIVersion: t.res.gvk.GroupVersion().String()}, lm, items})
}

// listRequest runs a list request's query.
func (s *Server) listRequest(r *http.Request, t target) (listPage, error) {
	q := r.URL.Query()
	sel, err := parseSelector(q, t.res)
	if err != nil {
		return listPage{}, err
	}
	limit := 0
	if l := q.Get("limit"); l != "" {
		if limit, err = strconv.Atoi(l); err != nil || limit < 0 {
			return listPage{}, apierrors.NewBadRequest(fmt.Sprintf("invalid limit %q", l))
		}
	}
	var rev int64
	after := ""
	if c := q.Get("continue"); c != "" {
		tok, err := decodeContinue(c)
		if err != nil {
			return listPage{}, err
		}
		rev, after = max(tok.Revision, 0), tok.After
		page, err := s.collect(t, sel, rev, after, limit)
		if apierrors.IsResourceExpired(err) {
			return listPage{}, expiredContinue(after)
		}
		return page, err
	}
	if rv := q.Get("resourceVersion"); rv != "" && rv != "0" && q.Get("resourceVersionMatch") == string(metav1.ResourceVersionMatchExact) {
		if rev, err = strconv.ParseInt(rv, 10, 64); err != nil {
			return listPage{}, apierrors.NewBadRequest(fmt.Sprintf("invalid resourceVersion %q", rv))
		}
	}
	return s.collect(t, sel, rev, after, limit)
}

// expiredContinue is Kubernetes' answer to a continue token whose
// revision was compacted: 410 Gone, with a token that continues from the
// same key at the current revision (an inconsistent list).
func expiredContinue(after string) error {
	err := apierrors.NewResourceExpired("The provided continue parameter is too old to display a consistent list result. " +
		"You can start a new list without the continue parameter, or use the continue token in this response to retrieve " +
		"the remainder of the results. Continuing with the provided token results in an inconsistent list - objects that " +
		"were created, modified, or deleted between the time the first chunk was returned and now may show up in the list.")
	err.ErrStatus.ListMeta.Continue = continueToken{Revision: -1, After: after}.encode()
	return err
}

// wantsTable is whether the client asked for a Table (kubectl get does).
func wantsTable(r *http.Request) bool {
	for _, accept := range r.Header.Values("Accept") {
		for _, part := range splitAccept(accept) {
			if part["as"] == "Table" && part["g"] == "meta.k8s.io" && part["v"] == "v1" {
				return true
			}
		}
	}
	return false
}

// writeObject answers with obj, or with it as a Table.
func (s *Server) writeObject(w http.ResponseWriter, r *http.Request, res *resource, code int, obj runtime.Object) {
	if !wantsTable(r) {
		if wantsMetadata(r) {
			pom, err := partialMetadata(obj)
			if err != nil {
				writeStatus(w, apierrors.NewInternalError(err))
				return
			}
			writeJSON(w, code, pom)
			return
		}
		writeJSON(w, code, obj)
		return
	}
	tbl, err := s.table(res, []runtime.Object{obj}, r.URL.Query().Get("includeObject"), true)
	if err != nil {
		writeStatus(w, err)
		return
	}
	m, _ := meta.Accessor(obj)
	tbl.ResourceVersion = m.GetResourceVersion()
	writeJSON(w, code, tbl)
}
