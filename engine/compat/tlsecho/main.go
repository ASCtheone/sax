// Command tlsecho serves HTTPS and answers each request with what a
// sandbox's credential must change: its Authorization and X-Api-Key
// headers and its Host. With -get it is the client instead: it fetches a
// URL as a sandboxed tool would (HTTPS_PROXY, SSL_CERT_FILE) and prints
// the body. CI runs both sides of sax cm sandbox --cred (engine.yml).
package main

import (
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"
)

func main() {
	addr := flag.String("addr", ":443", "listen address")
	cert := flag.String("cert", "cert.pem", "certificate (PEM)")
	key := flag.String("key", "key.pem", "key (PEM)")
	get := flag.String("get", "", "fetch this URL and print the body")
	auth := flag.String("auth", "", "with -get: the Authorization header to send")
	flag.Parse()
	if *get != "" {
		if err := fetch(os.Stdout, *get, *auth); err != nil {
			log.Fatal(err)
		}
		return
	}
	srv := &http.Server{Addr: *addr, Handler: http.HandlerFunc(echo), ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServeTLS(*cert, *key))
}

func echo(w http.ResponseWriter, r *http.Request) {
	fmt.Fprintf(w, "authorization=%s\nx-api-key=%s\nhost=%s\n",
		r.Header.Get("Authorization"), r.Header.Get("X-Api-Key"), r.Host)
}

// fetch GETs u with the default transport (the environment's proxy and
// roots) and copies a 200's body to out.
func fetch(out io.Writer, u, auth string) error {
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", u, resp.Status)
	}
	_, err = io.Copy(out, resp.Body)
	return err
}
