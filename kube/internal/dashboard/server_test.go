package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNewNeedsClientsAndALongToken(t *testing.T) {
	r := newRig(t, nil)
	c := Clients{Kube: r.kube, Dynamic: r.dyn}
	if _, err := New(Clients{}, Options{Token: testToken}); err == nil {
		t.Error("no clients: want an error")
	}
	if _, err := New(c, Options{Token: "short"}); err == nil {
		t.Error("a short token: want an error")
	}
	if _, err := New(c, Options{Token: testToken}); err != nil {
		t.Errorf("defaults: %v", err)
	}
}

func TestNewTokenIsRandomAndLong(t *testing.T) {
	a, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewToken()
	if len(a) != 64 || a == b {
		t.Errorf("tokens %q, %q", a, b)
	}
}

func TestAPINeedsTheToken(t *testing.T) {
	r := newRig(t, nil)
	for _, p := range []string{"/api/overview", "/api/pods", "/api/watch", "/static/app.js", "/api/object?version=v1&resource=pods&name=x"} {
		if rec := r.do(t, http.MethodGet, p, "", false); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without the token: %d", p, rec.Code)
		}
		if rec := r.do(t, http.MethodGet, p, "", false, "Authorization", "Bearer wrong"); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s with a wrong token: %d", p, rec.Code)
		}
		if rec := r.do(t, http.MethodGet, p, "", false, "Cookie", CookieName+"=wrong"); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s with a wrong cookie: %d", p, rec.Code)
		}
	}
	if rec := r.do(t, http.MethodPost, "/api/delete", `{}`, false); rec.Code != http.StatusUnauthorized {
		t.Errorf("a change without the token: %d", rec.Code)
	}
}

func TestTheURLsTokenBecomesACookie(t *testing.T) {
	r := newRig(t, nil)
	rec := r.do(t, http.MethodGet, "/?token="+testToken, "", false)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("got %d to %q", rec.Code, rec.Header().Get("Location"))
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != CookieName || cookies[0].Value != testToken ||
		!cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookie %+v", cookies)
	}
	rec = r.do(t, http.MethodGet, "/api/namespaces", "", false, "Cookie", CookieName+"="+testToken)
	if rec.Code != http.StatusOK {
		t.Errorf("with the cookie: %d %s", rec.Code, rec.Body)
	}
	if rec := r.do(t, http.MethodGet, "/?token=wrong", "", false); rec.Code != http.StatusUnauthorized || len(rec.Result().Cookies()) != 0 {
		t.Errorf("a wrong token: %d, cookies %v", rec.Code, rec.Result().Cookies())
	}
	if rec := r.do(t, http.MethodGet, "/", "", false); rec.Code != http.StatusUnauthorized {
		t.Errorf("the page without the token: %d", rec.Code)
	}
}

func TestIndexServesWithItsSecurityHeaders(t *testing.T) {
	r := newRig(t, nil)
	rec := r.do(t, http.MethodGet, "/", "", true)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `<script src="/static/app.js" defer>`) {
		t.Fatalf("index: %d %s", rec.Code, rec.Body)
	}
	h := rec.Header()
	csp := h.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "script-src 'self'", "frame-ancestors 'none'", "connect-src 'self'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP %q lacks %q", csp, want)
		}
	}
	if strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") {
		t.Errorf("CSP allows inline code: %q", csp)
	}
	for k, v := range map[string]string{"X-Content-Type-Options": "nosniff", "X-Frame-Options": "DENY",
		"Referrer-Policy": "no-referrer", "Content-Type": "text/html; charset=utf-8"} {
		if h.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, h.Get(k), v)
		}
	}
	if h.Get("Access-Control-Allow-Origin") != "" {
		t.Error("no CORS")
	}
	for _, f := range []string{"/static/app.js", "/static/app.css"} {
		if rec := r.do(t, http.MethodGet, f, "", true); rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Errorf("%s: %d", f, rec.Code)
		}
	}
}

func TestTheIndexHasNoInlineCode(t *testing.T) {
	b, err := staticFiles.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, bad := range []string{"<script>", "style=", " onclick=", "<style"} {
		if strings.Contains(s, bad) {
			t.Errorf("index.html has %q, which the CSP blocks", bad)
		}
	}
}

func TestChangesNeedTheHeaderAndThisOrigin(t *testing.T) {
	r := newRig(t, nil)
	body := `{"ref":{"version":"v1","resource":"pods","namespace":"default","name":"x"}}`
	if rec := r.do(t, http.MethodPost, "/api/delete", body, true, ActionHeader, ""); rec.Code != http.StatusForbidden {
		t.Errorf("without %s: %d", ActionHeader, rec.Code)
	}
	if rec := r.do(t, http.MethodPost, "/api/delete", body, true, "Origin", "http://evil.example"); rec.Code != http.StatusForbidden {
		t.Errorf("another origin: %d", rec.Code)
	}
	// the same origin passes the guard (and finds no pod)
	if rec := r.do(t, http.MethodPost, "/api/delete", body, true, "Origin", "http://example.com"); rec.Code != http.StatusNotFound {
		t.Errorf("this origin: %d %s", rec.Code, rec.Body)
	}
	if rec := r.do(t, http.MethodGet, "/api/delete", "", true); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET of a change: %d", rec.Code)
	}
}

func TestBadBodiesAreRefused(t *testing.T) {
	r := newRig(t, nil)
	for _, body := range []string{"", "{", `{"nope":1}`, `{"ref":{"version":"v1","resource":"pods"}}`,
		`{"ref":{"version":"v1","resource":"pods","name":"../x"}}`, `{"ref":{"version":"v1","resource":"pods","namespace":"A_B","name":"x"}}`} {
		if rec := r.do(t, http.MethodPost, "/api/delete", body, true); rec.Code != http.StatusBadRequest {
			t.Errorf("body %q: %d %s", body, rec.Code, rec.Body)
		}
	}
	big := `{"ref":{"version":"v1","resource":"pods","name":"` + strings.Repeat("x", maxBodyBytes) + `"}}`
	if rec := r.do(t, http.MethodPost, "/api/delete", big, true); rec.Code != http.StatusBadRequest {
		t.Errorf("a huge body: %d", rec.Code)
	}
}

func TestWriteErrWithoutAStatusIs500(t *testing.T) {
	rec := httptest.NewRecorder()
	writeErr(rec, errString("boom"))
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "boom") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

type errString string

func (e errString) Error() string { return string(e) }
