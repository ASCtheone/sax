package cmm

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
)

// PsOptions are docker compose ps's flags that sax cmm takes.
type PsOptions struct {
	All      bool
	Quiet    bool
	Services []string
}

// Ps lists the project's containers like docker compose ps.
func (r *Runner) Ps(ctx context.Context, w io.Writer, o PsOptions) error {
	res, err := r.Engine.ContainerList(ctx, client.ContainerListOptions{All: o.All, Filters: projectFilter(r.Project.Name, "").Add("label", labelOneoff+"=False")})
	if err != nil {
		return fmt.Errorf("list containers: %w", err)
	}
	want := map[string]bool{}
	for _, s := range o.Services {
		want[s] = true
	}
	var items []container.Summary
	for _, c := range res.Items {
		if len(want) == 0 || want[c.Labels[labelService]] {
			items = append(items, c)
		}
	}
	sort.Slice(items, func(i, j int) bool { return displayName(items[i]) < displayName(items[j]) })
	if o.Quiet {
		for _, c := range items {
			fmt.Fprintln(w, c.ID)
		}
		return nil
	}
	tw := tabwriter.NewWriter(w, 0, 4, 3, ' ', 0)
	fmt.Fprintln(tw, "NAME\tIMAGE\tCOMMAND\tSERVICE\tSTATUS\tPORTS")
	for _, c := range items {
		fmt.Fprintf(tw, "%s\t%s\t%q\t%s\t%s\t%s\n", displayName(c), c.Image, shorten(c.Command, 20), c.Labels[labelService], c.Status, portsText(c.Ports))
	}
	return tw.Flush()
}

func shorten(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

// portsText is docker's "0.0.0.0:8080->80/tcp, 443/tcp".
func portsText(ports []container.PortSummary) string {
	var out []string
	for _, p := range ports {
		if p.PublicPort != 0 {
			host := "0.0.0.0"
			if p.IP.IsValid() {
				host = p.IP.String()
			}
			out = append(out, fmt.Sprintf("%s:%d->%d/%s", host, p.PublicPort, p.PrivatePort, p.Type))
			continue
		}
		out = append(out, fmt.Sprintf("%d/%s", p.PrivatePort, p.Type))
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}
