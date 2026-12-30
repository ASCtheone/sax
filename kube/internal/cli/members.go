package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/asc/sax/kube/internal/replica"
)

// MembersPath lists the control-plane servers (GET) and removes one
// (DELETE MembersPath/ID), for the admin.
const MembersPath = "/sax/v1/members"

// memberStatus is a control-plane server, as the server asked sees it.
type memberStatus struct {
	ID     string `json:"id"`
	URL    string `json:"url"`
	Leader bool   `json:"leader"`
	// Reachable is whether the leader heard from it lately; nil when the
	// server asked does not lead, and cannot tell.
	Reachable *bool `json:"reachable,omitempty"`
}

// membersHandler serves MembersPath; peersOnly (the admin) wraps it.
func membersHandler(rep *replica.Replica) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+MembersPath, func(w http.ResponseWriter, _ *http.Request) {
		leads := rep.IsLeader()
		reach := map[uint64]bool{}
		for _, m := range rep.Reachable() {
			reach[m.ID] = true
		}
		out := []memberStatus{}
		for _, m := range rep.Members() {
			s := memberStatus{ID: strconv.FormatUint(m.ID, 16), URL: m.URL, Leader: m.ID == rep.Leader()}
			if leads {
				r := reach[m.ID]
				s.Reachable = &r
			}
			out = append(out, s)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("DELETE "+MembersPath+"/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseUint(r.PathValue("id"), 16, 64)
		if err != nil || id == 0 {
			http.Error(w, "a server's id is the hex sax k members shows", http.StatusBadRequest)
			return
		}
		known := false
		for _, m := range rep.Members() {
			known = known || m.ID == id
		}
		if !known {
			http.Error(w, "no such server", http.StatusNotFound)
			return
		}
		if len(rep.Members()) == 1 {
			http.Error(w, "the last server", http.StatusConflict)
			return
		}
		if err := rep.RemoveMember(r.Context(), id); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

// membersCmd is sax k members [remove ID]: the control plane's servers.
func membersCmd(ctx context.Context, args []string, e Env) error {
	fs := flag.NewFlagSet("members", flag.ContinueOnError)
	kcFlag := fs.String("kubeconfig", "", "")
	var remove string
	if len(args) > 0 && args[0] == "remove" {
		if len(args) < 2 || strings.HasPrefix(args[1], "-") {
			return usageError{errors.New("members remove ID")}
		}
		remove, args = args[1], args[2:]
	}
	if err := parse(fs, args); err != nil {
		return err
	}
	conf, err := clientcmd.BuildConfigFromFlags("", statusKubeconfig(*kcFlag, e))
	if err != nil {
		return fmt.Errorf("no kubeconfig (the admin's, from sax k kubeconfig): %w", err)
	}
	client, err := rest.HTTPClientFor(conf)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	base := strings.TrimSuffix(conf.Host, "/") + MembersPath
	if remove != "" {
		if _, err := call(ctx, client, http.MethodDelete, base+"/"+remove, http.StatusNoContent); err != nil {
			return err
		}
		fmt.Fprintf(e.Out, "removed server %s from the control plane: stop it (systemctl stop %s) before it runs again\n", remove, serverUnit)
		return nil
	}
	body, err := call(ctx, client, http.MethodGet, base, http.StatusOK)
	if err != nil {
		return err
	}
	var ms []memberStatus
	if err := json.Unmarshal(body, &ms); err != nil {
		return err
	}
	tw := tabwriter.NewWriter(e.Out, 0, 8, 3, ' ', 0)
	fmt.Fprintln(tw, "ID\tURL\tROLE\tREACHABLE")
	for _, m := range ms {
		role, reach := "follower", "?"
		if m.Leader {
			role = "leader"
		}
		if m.Reachable != nil {
			reach = map[bool]string{true: "yes", false: "no"}[*m.Reachable]
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", m.ID, m.URL, role, reach)
	}
	return tw.Flush()
}

func call(ctx context.Context, client *http.Client, method, url string, want int) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != want {
		return nil, fmt.Errorf("the server refused: %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return body, nil
}
