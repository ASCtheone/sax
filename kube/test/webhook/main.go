// Command webhook is a tiny admission webhook for sax k's end-to-end
// tests: over HTTPS, /validate refuses objects labelled deny=true and
// allows the others; /mutate adds the label admitted=yes.
//
//	webhook --listen :8443 --cert tls.crt --key tls.key
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"

	admissionv1 "k8s.io/api/admission/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func main() {
	listen := flag.String("listen", ":8443", "the address to serve on")
	cert := flag.String("cert", "tls.crt", "the server certificate (PEM)")
	key := flag.String("key", "tls.key", "its key (PEM)")
	flag.Parse()
	srv := &http.Server{Addr: *listen, Handler: handler(), ReadHeaderTimeout: 10 * time.Second}
	log.Printf("webhook: serving on %s", *listen)
	if err := srv.ListenAndServeTLS(*cert, *key); err != nil {
		fmt.Fprintln(os.Stderr, "webhook:", err)
		os.Exit(1)
	}
}

func handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /validate", review(validate))
	mux.HandleFunc("POST /mutate", review(mutate))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	return mux
}

// review decodes an AdmissionReview, answers it with decide's response,
// and logs the decision.
func review(decide func(*admissionv1.AdmissionRequest, *metav1.PartialObjectMetadata) *admissionv1.AdmissionResponse) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var rev admissionv1.AdmissionReview
		if err := json.NewDecoder(io.LimitReader(r.Body, 3<<20)).Decode(&rev); err != nil || rev.Request == nil {
			http.Error(w, "not an AdmissionReview", http.StatusBadRequest)
			return
		}
		var obj metav1.PartialObjectMetadata
		if len(rev.Request.Object.Raw) > 0 {
			if err := json.Unmarshal(rev.Request.Object.Raw, &obj); err != nil {
				http.Error(w, "bad object: "+err.Error(), http.StatusBadRequest)
				return
			}
		}
		resp := decide(rev.Request, &obj)
		resp.UID = rev.Request.UID
		log.Printf("webhook: %s %s %s/%s: allowed %v", r.URL.Path, rev.Request.Operation, rev.Request.Namespace, rev.Request.Name, resp.Allowed)
		rev.Request, rev.Response = nil, resp
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rev)
	}
}

func validate(_ *admissionv1.AdmissionRequest, obj *metav1.PartialObjectMetadata) *admissionv1.AdmissionResponse {
	if obj.Labels["deny"] == "true" {
		return &admissionv1.AdmissionResponse{Result: &metav1.Status{Code: http.StatusForbidden,
			Message: "objects labelled deny=true are refused by the test webhook"}}
	}
	return &admissionv1.AdmissionResponse{Allowed: true}
}

func mutate(_ *admissionv1.AdmissionRequest, obj *metav1.PartialObjectMetadata) *admissionv1.AdmissionResponse {
	patch := `[{"op":"add","path":"/metadata/labels","value":{"admitted":"yes"}}]`
	if obj.Labels != nil {
		patch = `[{"op":"add","path":"/metadata/labels/admitted","value":"yes"}]`
	}
	pt := admissionv1.PatchTypeJSONPatch
	return &admissionv1.AdmissionResponse{Allowed: true, PatchType: &pt, Patch: []byte(patch)}
}
