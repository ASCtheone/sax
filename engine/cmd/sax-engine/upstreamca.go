package main

import (
	"crypto/x509"
	"fmt"
	"os"
)

// upstreamRoots are the system's roots plus the CAs in file (none: nil,
// the system's alone), for the hosts sandbox credentials go to.
func upstreamRoots(file string) (*x509.CertPool, error) {
	if file == "" {
		return nil, nil
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("--egress-upstream-ca: %w", err)
	}
	pool, err := x509.SystemCertPool()
	if err != nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(b) {
		return nil, fmt.Errorf("--egress-upstream-ca: no certificate in %s", file)
	}
	return pool, nil
}
