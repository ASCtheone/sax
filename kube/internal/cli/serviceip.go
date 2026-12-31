package cli

import "net/netip"

// serviceIP is the kubernetes service's cluster IP (the service CIDR's
// first), for the server certificate: pods dial it
// (KUBERNETES_SERVICE_HOST) and check the certificate holds it. None
// for a CIDR that doesn't parse (the server refuses it later).
func serviceIP(cidr string) []string {
	p, err := netip.ParsePrefix(cidr)
	if err != nil {
		return nil
	}
	return []string{p.Masked().Addr().Next().String()}
}
