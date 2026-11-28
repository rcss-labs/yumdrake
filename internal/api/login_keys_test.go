package api

import (
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"testing"
)

func TestSourceGateAllowsOneHolderPerSourceAndLeavesNoEntries(t *testing.T) {
	g := newSourceGate()
	release, ok := g.tryAcquire("a")
	if !ok {
		t.Fatal("first acquire of a source was refused")
	}
	if _, ok := g.tryAcquire("a"); ok {
		t.Fatal("a second holder of the same source was admitted")
	}
	if other, ok := g.tryAcquire("b"); !ok {
		t.Fatal("another source was refused")
	} else {
		other()
	}
	release()
	if again, ok := g.tryAcquire("a"); !ok {
		t.Fatal("the source stayed taken after release")
	} else {
		again()
	}
	if n := g.size(); n != 0 {
		t.Fatalf("%d entries left after every release", n)
	}
}

func TestSourceGateDoesNotLeakUnderConcurrency(t *testing.T) {
	g := newSourceGate()
	var wg sync.WaitGroup
	for i := range 64 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			source := fmt.Sprintf("src-%d", i%8)
			for range 200 {
				if release, ok := g.tryAcquire(source); ok {
					release()
				}
			}
		}()
	}
	wg.Wait()
	if n := g.size(); n != 0 {
		t.Fatalf("%d entries left after all requests finished", n)
	}
}

func TestSourceKeyOfAnUnreadableAddressIsOneSharedKey(t *testing.T) {
	if got := sourceKey(netip.Addr{}); got != unknownSource {
		t.Fatalf("sourceKey of an invalid address = %q, want %q", got, unknownSource)
	}
	if got := sourceKey(netip.MustParseAddr("203.0.113.9")); got != "203.0.113.9" {
		t.Fatalf("sourceKey = %q", got)
	}
}

func TestLoginKeysHoldNoRawEmailOrAddress(t *testing.T) {
	const prefix = "p:"
	pattern, backstop := LoginFailureKeys(prefix, "  Admin@Example.Test ")
	for _, key := range []string{pattern, backstop, loginFailureKey(prefix, "admin@example.test", "203.0.113.9"), loginSourceKey(prefix, "203.0.113.9")} {
		if !strings.HasPrefix(key, prefix) || strings.Contains(strings.ToLower(key), "example") || strings.Contains(key, "203.0.113") {
			t.Errorf("key %q lacks the prefix or holds a raw value", key)
		}
	}
	if !strings.HasPrefix(loginFailureKey(prefix, "ADMIN@example.test ", "x"), strings.TrimSuffix(pattern, "*")) {
		t.Error("the per-source counter does not match the unlock pattern")
	}
}
