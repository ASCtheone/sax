package egress

import (
	"errors"
	"time"
)

// Decision is one thing the proxy did with a request: allow (tunnelled
// or forwarded), credential (forwarded with a credential), deny or error.
type Decision struct {
	Time   time.Time
	Action string
	Method string
	Target string // host:port
	Client string // the sandbox's address
	Reason string `json:",omitempty"` // deny and error
}

// decide records d: the log line, and OnDecision.
func (p *Proxy) decide(d Decision) {
	d.Time = time.Now().UTC()
	if d.Reason != "" {
		p.logf("egress %s %s %s from %s: %s", d.Action, d.Method, d.Target, d.Client, d.Reason)
	} else {
		p.logf("egress %s %s %s from %s", d.Action, d.Method, d.Target, d.Client)
	}
	if p.OnDecision != nil {
		p.OnDecision(d)
	}
}

// denial is a deny decision for err, naming the target it refused.
func denial(method, target, client string, err error) Decision {
	d := Decision{Action: "deny", Method: method, Target: target, Client: client, Reason: err.Error()}
	var de *DeniedError
	if errors.As(err, &de) {
		d.Reason = de.Reason
		if de.Target != "proxy" {
			d.Target = de.Target
		}
	}
	return d
}

// SetPolicy replaces the policy for connections from now on; tunnels
// already open keep going.
func (p *Proxy) SetPolicy(pol Policy) { p.policy.Store(&pol) }

// CurrentPolicy is the policy in force: SetPolicy's, else Policy.
func (p *Proxy) CurrentPolicy() Policy {
	if pol := p.policy.Load(); pol != nil {
		return *pol
	}
	return p.Policy
}
