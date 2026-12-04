// Package safenet is the network access shared by everything Yumdrake does on
// an address a job's author wrote (the URL of a verify step, the webhook of a
// job): the connection goes only to an address that was checked, so the
// request cannot be turned against the host it runs on or the cloud's
// metadata service.
//
//   - Every address a name resolves to is checked before a connection is made,
//     and the connection goes to the very address that was checked (the name is
//     resolved once per connection, by this code, not again by the HTTP stack),
//     so a DNS answer that changes between a check and a connect cannot send the
//     request elsewhere. The dialer re-checks the address it actually connects
//     to. Refused: loopback, link-local (169.254.0.0/16, fe80::/10), the
//     unspecified address, multicast, the cloud metadata IPv6 range
//     (fd00:ec2::/32), and the same addresses written as IPv4-mapped,
//     IPv4-compatible (::a.b.c.d), IPv4-translated (::ffff:0:a.b.c.d) or NAT64
//     (64:ff9b::/96) IPv6. Private ranges (10/8, 172.16/12, 192.168/16, the rest
//     of fc00::/7) are allowed: internal services are a legitimate target.
//   - The operator may narrow this further (Deny and Allow): a host name that
//     matches a deny entry, or an address in a deny CIDR, is refused; with an
//     allow list only matching hosts and addresses are called.
package safenet

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"syscall"
	"time"

	"github.com/rcss-labs/yumdrake/internal/hostrules"
)

// ForbiddenError is an address that may not be called.
type ForbiddenError struct{ Why string }

func (e *ForbiddenError) Error() string { return "address refused: " + e.Why }

// PolicyError is a host or address the operator's settings do not allow.
type PolicyError struct{}

func (*PolicyError) Error() string { return "refused by the operator's settings" }

// Network is how a call reaches the network. The zero value is the production
// rule set; only tests set Lookup and AllowLoopback.
type Network struct {
	// Lookup resolves a host name; nil means the system resolver.
	Lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	// AllowLoopback lets the call reach loopback addresses, so a test can use an
	// httptest server. There is no way to set it from configuration.
	AllowLoopback bool
	// Deny and Allow are the operator's limits.
	Deny, Allow hostrules.Rules
}

// hostAllowed says whether the operator's allow list names the host itself; it
// is also true when there is no allow list.
func (n Network) hostAllowed(host string) bool {
	return n.Allow.Empty() || n.Allow.MatchHost(host)
}

// addrAllowed applies the operator's limits to an address the connection will
// use: a deny entry refuses it; with an allow list, so does an address outside
// the allowed ranges unless the host name itself was allowed.
func (n Network) addrAllowed(addr netip.Addr, hostOK bool) bool {
	if n.Deny.MatchAddr(addr) {
		return false
	}
	return hostOK || n.Allow.MatchAddr(addr)
}

// ForbiddenAddress says why addr may not be called, or "" when it may.
func ForbiddenAddress(addr netip.Addr, allowLoopback bool) string {
	addr = addr.WithZone("").Unmap()
	if addr.Is6() && addr != netip.IPv6Loopback() && !addr.IsUnspecified() {
		b := addr.As16()
		switch {
		// NAT64 (64:ff9b::/96), the deprecated IPv4-compatible form (::a.b.c.d) and
		// the IPv4-translated form (::ffff:0:a.b.c.d) carry an IPv4 address in
		// their last four bytes: judge that address.
		case b[0] == 0x00 && b[1] == 0x64 && b[2] == 0xff && b[3] == 0x9b && allZero(b[4:12]),
			allZero(b[:12]),
			allZero(b[:8]) && b[8] == 0xff && b[9] == 0xff && b[10] == 0 && b[11] == 0:
			return ForbiddenAddress(netip.AddrFrom4([4]byte(b[12:16])), allowLoopback)
		// fd00:ec2::/32 is the cloud metadata service's IPv6 address range; the
		// rest of fc00::/7 stays allowed.
		case b[0] == 0xfd && b[1] == 0x00 && b[2] == 0x0e && b[3] == 0xc2:
			return "a cloud metadata address"
		}
	}
	switch {
	case addr.IsUnspecified(), addr.Is4() && addr.As4()[0] == 0:
		return "an unspecified address"
	case addr.IsLoopback():
		if allowLoopback {
			return ""
		}
		return "a loopback address"
	case addr.IsLinkLocalUnicast(), addr.IsLinkLocalMulticast():
		return "a link-local address"
	case addr.IsMulticast():
		return "a multicast address"
	}
	return ""
}

func allZero(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

// Resolve returns the addresses of host: itself when it is one, else the
// lookup's answer.
func (n Network) Resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if addr, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{addr}, nil
	}
	if n.Lookup != nil {
		return n.Lookup(ctx, host)
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// DialContext resolves the host, refuses the connection when any address it
// resolves to is forbidden, and connects to the checked addresses themselves.
// It has the signature of http.Transport.DialContext.
func (n Network) DialContext(ctx context.Context, _, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	if n.Deny.MatchHost(host) || (!n.Allow.Empty() && !n.Allow.MatchHost(host) && !n.Allow.HasAddrRules()) {
		return nil, &PolicyError{} // refused before the name is even looked up
	}
	hostOK := n.hostAllowed(host)
	addrs, err := n.Resolve(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("no address for %s", host)
	}
	for _, addr := range addrs {
		if why := ForbiddenAddress(addr, n.AllowLoopback); why != "" {
			return nil, &ForbiddenError{why}
		}
		if !n.addrAllowed(addr, hostOK) {
			return nil, &PolicyError{}
		}
	}
	dialer := net.Dialer{
		Timeout: 5 * time.Second,
		// The last line of defence: whatever address is about to be connected is checked again.
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			addr, err := netip.ParseAddr(host)
			if err != nil {
				return err
			}
			if why := ForbiddenAddress(addr, n.AllowLoopback); why != "" {
				return &ForbiddenError{why}
			}
			if !n.addrAllowed(addr, hostOK) {
				return &PolicyError{}
			}
			return nil
		},
	}
	var last error
	for _, addr := range addrs {
		conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(addr.WithZone("").String(), port))
		if err == nil {
			return conn, nil
		}
		last = err
	}
	return nil, last
}
