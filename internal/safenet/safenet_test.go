package safenet

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/hostrules"
)

func TestPrivateAddress(t *testing.T) {
	for addr, want := range map[string]bool{
		"10.1.2.3": true, "172.16.0.1": true, "172.31.255.255": true, "172.32.0.1": false, "192.168.0.9": true,
		"100.64.0.1": true, "100.127.255.255": true, "100.128.0.1": false, "fc00::1": true, "fd12::1": true,
		"::ffff:10.0.0.1": true, "8.8.8.8": false, "2606:4700::1": false,
	} {
		if got := PrivateAddress(netip.MustParseAddr(addr)); got != want {
			t.Errorf("PrivateAddress(%s) = %v, want %v", addr, got, want)
		}
	}
}

func lookupTo(addr string) func(context.Context, string) ([]netip.Addr, error) {
	return func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr(addr)}, nil
	}
}

func TestRefusePrivateRefusesPrivateAddressesUnlessTheOperatorLetsTheHostOrNetworkIn(t *testing.T) {
	rules := func(entries string) hostrules.Rules {
		r, err := hostrules.Parse(hostrules.Split(entries))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	tests := []struct {
		name  string
		n     Network
		host  string
		addr  string
		refus bool
	}{
		{"private refused by default", Network{RefusePrivate: true, Lookup: lookupTo("10.0.0.5")}, "hooks.corp.example.com", "10.0.0.5", true},
		{"public passes", Network{RefusePrivate: true, Lookup: lookupTo("93.184.216.34")}, "hooks.example.com", "93.184.216.34", false},
		{"allowed by host name", Network{RefusePrivate: true, PrivateAllow: rules("*.corp.example.com"), Lookup: lookupTo("10.0.0.5")}, "hooks.corp.example.com", "10.0.0.5", false},
		{"allowed by network", Network{RefusePrivate: true, PrivateAllow: rules("10.0.0.0/24"), Lookup: lookupTo("10.0.0.5")}, "hooks.corp.example.com", "10.0.0.5", false},
		{"another private network stays refused", Network{RefusePrivate: true, PrivateAllow: rules("10.0.0.0/24"), Lookup: lookupTo("10.9.0.5")}, "hooks.corp.example.com", "10.9.0.5", true},
		{"the allow list never opens loopback", Network{RefusePrivate: true, PrivateAllow: rules("127.0.0.0/8"), Lookup: lookupTo("127.0.0.1")}, "hooks.example.com", "127.0.0.1", true},
		{"the allow list never opens the metadata address", Network{RefusePrivate: true, PrivateAllow: rules("169.254.0.0/16"), Lookup: lookupTo("169.254.169.254")}, "hooks.example.com", "169.254.169.254", true},
		{"private is open when not refused (verify)", Network{Lookup: lookupTo("10.0.0.5")}, "internal.example.com", "10.0.0.5", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond) // an allowed address is dialled for real: give up soon
			defer cancel()
			_, err := tc.n.DialContext(ctx, "tcp", tc.host+":9")
			var forbidden *ForbiddenError
			var policy *PolicyError
			refused := errors.As(err, &forbidden) || errors.As(err, &policy)
			if refused != tc.refus {
				t.Fatalf("err = %v, refused %v, want %v", err, refused, tc.refus)
			}
		})
	}
}

// The dial-time check is the last line of defence: it refuses on its own
// whatever address the connection is about to use, whatever was checked before.
func TestControlRefusesWhatIsAboutToBeConnected(t *testing.T) {
	deny, err := hostrules.Parse(hostrules.Split("203.0.113.0/24"))
	if err != nil {
		t.Fatal(err)
	}
	n := Network{RefusePrivate: true, Deny: deny}
	control := n.control(n.hostAllowed("hooks.example.com"), false)
	for addr, wantRefused := range map[string]bool{
		"169.254.169.254:443": true, "127.0.0.1:443": true, "[fd00:ec2::254]:443": true, "10.0.0.1:443": true,
		"203.0.113.9:443": true, "93.184.216.34:443": false,
	} {
		err := control("tcp", addr, nil)
		if (err != nil) != wantRefused {
			t.Errorf("control(%s) = %v, want refused %v", addr, err, wantRefused)
		}
	}
}
