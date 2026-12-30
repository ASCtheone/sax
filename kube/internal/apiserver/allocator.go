package apiserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/netip"
	"strconv"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"

	"github.com/asc/sax/kube/internal/store"
)

// The services' network: cluster IPs and node ports, as Kubernetes'
// defaults.
const (
	DefaultServiceCIDR = "10.96.0.0/12"
	NodePortMin        = 30000
	NodePortMax        = 32767
)

// allocPrefix keeps who holds each cluster IP and node port. A claim
// whose service is gone (deleted, or a dry run) is free again: deleting
// a service needs no clean-up.
const allocPrefix = "/sax/allocations/"

// claim is a cluster IP's or node port's holder.
type claim struct {
	Namespace, Name string
	UID             types.UID
}

// SetServiceCIDR sets the cluster IPs' range, before the server serves.
func (s *Server) SetServiceCIDR(cidr string) error {
	p, err := netip.ParsePrefix(cidr)
	if err != nil {
		return fmt.Errorf("service CIDR %q: %w", cidr, err)
	}
	if !p.Addr().Is4() || p != p.Masked() || p.Bits() > 28 || p.Bits() < 8 {
		return fmt.Errorf("service CIDR %s: must be an IPv4 network between /8 and /28", cidr)
	}
	s.serviceCIDR = p
	return nil
}

// ServiceCIDR is the cluster IPs' range.
func (s *Server) ServiceCIDR() netip.Prefix { return s.serviceCIDR }

// claimKey is what kind's value is stored at.
func claimKey(kind, value string) string { return allocPrefix + kind + "/" + value }

// tryClaim takes value for c if it is free, or c has it already.
func (s *Server) tryClaim(kind, value string, c claim) (bool, error) {
	data, _ := json.Marshal(c)
	key := claimKey(kind, value)
	_, err := s.st.Create(key, data)
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, store.ErrExists) {
		return false, err
	}
	kv, err := s.st.Get(key)
	if errors.Is(err, store.ErrNotFound) {
		return s.tryClaim(kind, value, c) // released meanwhile
	}
	if err != nil {
		return false, err
	}
	var held claim
	if json.Unmarshal(kv.Value, &held) == nil && (held.UID == c.UID || !s.serviceExists(held)) {
		if held.UID == c.UID {
			return true, nil
		}
		_, err := s.st.Update(key, data, kv.ModRevision)
		if errors.Is(err, store.ErrConflict) {
			return false, nil // someone else took it over
		}
		return err == nil, err
	}
	return false, nil
}

// serviceExists is whether c's service is still there.
func (s *Server) serviceExists(c claim) bool {
	res := s.byGV[servicesGV]["services"]
	kv, err := s.st.Get(res.key(c.Namespace, c.Name))
	if err != nil {
		return !errors.Is(err, store.ErrNotFound) // unsure: keep it held
	}
	obj, err := res.decodeStored(kv)
	if err != nil {
		return true
	}
	m, ok := obj.(interface{ GetUID() types.UID })
	return ok && m.GetUID() == c.UID
}

// claimIP gives c a cluster IP: ip if set, else the first free one.
func (s *Server) claimIP(ip string, c claim) (string, error) {
	cidr := s.serviceCIDR
	if ip != "" {
		a, err := netip.ParseAddr(ip)
		if err != nil || !cidr.Contains(a) || a == cidr.Addr() || a == lastAddr(cidr) {
			return "", apierrors.NewInvalid(serviceKind, c.Name, invalid("spec.clusterIP", ip,
				fmt.Sprintf("must be an address in the service CIDR %s", cidr)))
		}
		ok, err := s.tryClaim("serviceips", a.String(), c)
		if err != nil {
			return "", apierrors.NewInternalError(err)
		}
		if !ok {
			return "", apierrors.NewInvalid(serviceKind, c.Name, invalid("spec.clusterIP", ip,
				"provided IP is already allocated"))
		}
		return a.String(), nil
	}
	size := new(big.Int).Lsh(big.NewInt(1), uint(32-cidr.Bits())).Int64()
	base := new(big.Int).SetBytes(cidr.Addr().AsSlice())
	// .1 is the kubernetes service's, as in Kubernetes; then in order
	for i := int64(2); i < size-1; i++ {
		b := new(big.Int).Add(base, big.NewInt(i)).FillBytes(make([]byte, 4))
		a := netip.AddrFrom4([4]byte(b)).String()
		ok, err := s.tryClaim("serviceips", a, c)
		if err != nil {
			return "", apierrors.NewInternalError(err)
		}
		if ok {
			return a, nil
		}
	}
	return "", apierrors.NewInternalError(fmt.Errorf("no cluster IP left in %s", cidr))
}

// claimNodePort gives c a node port: port if set, else the first free one.
func (s *Server) claimNodePort(port int32, path string, c claim) (int32, error) {
	if port != 0 {
		if port < NodePortMin || port > NodePortMax {
			return 0, apierrors.NewInvalid(serviceKind, c.Name, invalid(path, port,
				fmt.Sprintf("provided port is not in the valid range. The range of valid ports is %d-%d", NodePortMin, NodePortMax)))
		}
		ok, err := s.tryClaim("nodeports", strconv.Itoa(int(port)), c)
		if err != nil {
			return 0, apierrors.NewInternalError(err)
		}
		if !ok {
			return 0, apierrors.NewInvalid(serviceKind, c.Name, invalid(path, port, "provided port is already allocated"))
		}
		return port, nil
	}
	for p := int32(NodePortMin); p <= NodePortMax; p++ {
		ok, err := s.tryClaim("nodeports", strconv.Itoa(int(p)), c)
		if err != nil {
			return 0, apierrors.NewInternalError(err)
		}
		if ok {
			return p, nil
		}
	}
	return 0, apierrors.NewInternalError(errors.New("no node port left"))
}

func lastAddr(p netip.Prefix) netip.Addr {
	a := p.Masked().Addr().As4()
	host := uint32(1)<<(32-p.Bits()) - 1
	v := uint32(a[0])<<24 | uint32(a[1])<<16 | uint32(a[2])<<8 | uint32(a[3]) | host
	return netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)})
}

// release frees value if c holds it.
func (s *Server) release(kind, value string, c claim) {
	key := claimKey(kind, value)
	kv, err := s.st.Get(key)
	if err != nil {
		return
	}
	var held claim
	if json.Unmarshal(kv.Value, &held) == nil && held.UID == c.UID {
		_, _ = s.st.Delete(key, kv.ModRevision)
	}
}
