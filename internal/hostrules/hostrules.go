// Package hostrules parses and matches the operator's lists of networks and
// host names: comma-separated CIDRs ("10.0.0.0/8"), single addresses
// ("10.1.2.3"), host names ("db.internal") and suffix patterns
// ("*.internal", which matches any name below internal but not internal
// itself).
package hostrules

import (
	"fmt"
	"net/netip"
	"regexp"
	"strings"
)

// Rules is a parsed list. The zero value is empty and matches nothing.
type Rules struct {
	prefixes []netip.Prefix
	hosts    map[string]bool // exact names, lower case, no trailing dot
	suffixes []string        // for "*.example.com": ".example.com"
}

var hostPattern = regexp.MustCompile(`^[a-z0-9_]([a-z0-9_-]*[a-z0-9_])?(\.[a-z0-9_]([a-z0-9_-]*[a-z0-9_])?)*$`)

// Parse reads a list of entries; empty entries are skipped. The error names
// the first entry that is neither a CIDR, an address, a host name nor a
// "*.suffix" pattern.
func Parse(entries []string) (Rules, error) {
	var rules Rules
	for _, raw := range entries {
		entry := strings.ToLower(strings.TrimSpace(raw))
		if entry == "" {
			continue
		}
		switch {
		case strings.Contains(entry, "/"):
			prefix, err := netip.ParsePrefix(entry)
			if err != nil {
				return Rules{}, fmt.Errorf("%q is not a CIDR", raw)
			}
			rules.prefixes = append(rules.prefixes, unmapPrefix(prefix.Masked()))
		case isAddr(entry):
			addr, _ := netip.ParseAddr(entry)
			rules.prefixes = append(rules.prefixes, netip.PrefixFrom(addr.Unmap(), addr.Unmap().BitLen()))
		case strings.HasPrefix(entry, "*."):
			suffix := strings.TrimSuffix(entry[2:], ".")
			if !hostPattern.MatchString(suffix) {
				return Rules{}, fmt.Errorf("%q is not a host pattern", raw)
			}
			rules.suffixes = append(rules.suffixes, "."+suffix)
		default:
			name := strings.TrimSuffix(entry, ".")
			if !hostPattern.MatchString(name) {
				return Rules{}, fmt.Errorf("%q is not a CIDR, a host name or a *.suffix pattern", raw)
			}
			if rules.hosts == nil {
				rules.hosts = map[string]bool{}
			}
			rules.hosts[name] = true
		}
	}
	return rules, nil
}

// unmapPrefix writes an IPv4-mapped IPv6 prefix (::ffff:a.b.c.d/N, N of 96 or
// more) as the IPv4 prefix it stands for, as MatchAddr unmaps addresses.
func unmapPrefix(prefix netip.Prefix) netip.Prefix {
	if prefix.Addr().Is4In6() && prefix.Bits() >= 96 {
		return netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
	}
	return prefix
}

func isAddr(s string) bool {
	_, err := netip.ParseAddr(s)
	return err == nil
}

// Split cuts a comma-separated value into entries.
func Split(value string) []string {
	var out []string
	for _, part := range strings.Split(value, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// Empty says whether the list has no entries at all.
func (r Rules) Empty() bool { return len(r.prefixes) == 0 && len(r.hosts) == 0 && len(r.suffixes) == 0 }

// MatchHost says whether the host name matches a name or suffix entry. An
// address is never matched here: use MatchAddr.
func (r Rules) MatchHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if isAddr(strings.Trim(host, "[]")) {
		return false
	}
	if r.hosts[host] {
		return true
	}
	for _, suffix := range r.suffixes {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

// MatchAddr says whether addr lies in a CIDR or address entry. An
// IPv4-mapped address is matched as the IPv4 address.
func (r Rules) MatchAddr(addr netip.Addr) bool {
	addr = addr.WithZone("").Unmap()
	for _, prefix := range r.prefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// HasAddrRules says whether the list holds any CIDR or address.
func (r Rules) HasAddrRules() bool { return len(r.prefixes) > 0 }
