//go:build integration

package cache

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"
	"testing"
	"time"

	valkey "github.com/valkey-io/valkey-go"
)

func randomHex(t *testing.T) string {
	t.Helper()
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b[:])
}

// createACLUser adds a throwaway user with the given rules and removes only
// that user on cleanup. The default user and every other user are not touched.
func createACLUser(t *testing.T, admin valkey.Client, name, password string, rules []string) {
	t.Helper()
	ctx := context.Background()
	args := append([]string{"ACL", "SETUSER", name, "on", ">" + password}, rules...)
	if err := admin.Do(ctx, admin.B().Arbitrary(args[0], args[1]).Args(args[2:]...).Build()).Error(); err != nil {
		t.Fatalf("ACL SETUSER: %v", err)
	}
	t.Cleanup(func() {
		_ = admin.Do(context.Background(), admin.B().Arbitrary("ACL", "DELUSER").Args(name).Build()).Error()
	})
}

func isNoPerm(err error) bool { return err != nil && strings.Contains(err.Error(), "NOPERM") }

func TestRunnerACLUserCanOnlyWake(t *testing.T) {
	addr := valkeyTestAddr(t)
	admin, err := Open(Options{Addr: addr})
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()

	suffix := randomHex(t)
	prefix := "test-acl-" + suffix + ":"
	user := "test-runner-" + suffix
	password := "pw-" + randomHex(t)
	createACLUser(t, admin, user, password, RunnerACLRules(prefix))

	t.Cleanup(func() {
		for _, k := range []string{prefix + "session:abc", prefix + "device:abc"} {
			_ = admin.Do(context.Background(), admin.B().Del().Key(k).Build()).Error()
		}
	})
	runner, err := Open(Options{Addr: addr, Username: user, Password: password})
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := Ping(ctx, runner); err != nil {
		t.Fatalf("Ping as the runner user: %v", err)
	}
	for _, key := range []string{prefix + "session:abc", prefix + "device:abc"} {
		if err := runner.Do(ctx, runner.B().Get().Key(key).Build()).Error(); !isNoPerm(err) {
			t.Errorf("GET %s = %v, want NOPERM", key, err)
		}
		if err := runner.Do(ctx, runner.B().Set().Key(key).Value("x").Build()).Error(); !isNoPerm(err) {
			t.Errorf("SET %s = %v, want NOPERM", key, err)
		}
	}
	if err := runner.Do(ctx, runner.B().Publish().Channel(prefix+"wake:1").Message("x").Build()).Error(); err != nil {
		t.Errorf("PUBLISH on a wake channel: %v", err)
	}
	if err := runner.Do(ctx, runner.B().Publish().Channel(prefix+"other").Message("x").Build()).Error(); !isNoPerm(err) {
		t.Errorf("PUBLISH on another channel = %v, want NOPERM", err)
	}

	// Subscribing to a wake channel works and a message reaches the runner.
	got := make(chan string, 1)
	subCtx, stop := context.WithCancel(ctx)
	defer stop()
	subErr := make(chan error, 1)
	go func() {
		subErr <- runner.Receive(subCtx, runner.B().Subscribe().Channel(prefix+"wake:2").Build(), func(m valkey.PubSubMessage) {
			select {
			case got <- m.Message:
			default:
			}
		})
	}()
	deadline := time.After(5 * time.Second)
	for received := false; !received; {
		if err := admin.Do(ctx, admin.B().Publish().Channel(prefix+"wake:2").Message("ping").Build()).Error(); err != nil {
			t.Fatal(err)
		}
		select {
		case <-got:
			received = true
		case err := <-subErr:
			t.Fatalf("subscribe on a wake channel failed: %v", err)
		case <-deadline:
			t.Fatal("no message received on the wake channel")
		case <-time.After(100 * time.Millisecond):
		}
	}
	stop()

	// A subscription to another channel is refused.
	badCtx, badCancel := context.WithTimeout(ctx, 3*time.Second)
	defer badCancel()
	err = runner.Receive(badCtx, runner.B().Subscribe().Channel(prefix+"other").Build(), func(valkey.PubSubMessage) {})
	if !isNoPerm(err) {
		t.Errorf("SUBSCRIBE to another channel = %v, want NOPERM", err)
	}
}

func TestOrchestratorACLUserStaysInsideItsPrefix(t *testing.T) {
	addr := valkeyTestAddr(t)
	admin, err := Open(Options{Addr: addr})
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()

	suffix := randomHex(t)
	prefix := "test-acl-" + suffix + ":"
	user := "test-orch-" + suffix
	password := "pw-" + randomHex(t)
	createACLUser(t, admin, user, password, OrchestratorACLRules(prefix))

	orch, err := Open(Options{Addr: addr, Username: user, Password: password})
	if err != nil {
		t.Fatal(err)
	}
	defer orch.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	own := prefix + "session:x"
	if err := orch.Do(ctx, orch.B().Set().Key(own).Value("v").Build()).Error(); err != nil {
		t.Fatalf("SET under the prefix: %v", err)
	}
	t.Cleanup(func() { _ = admin.Do(context.Background(), admin.B().Del().Key(own).Build()).Error() })
	if err := orch.Do(ctx, orch.B().Get().Key("someone-else:session:x").Build()).Error(); !isNoPerm(err) {
		t.Errorf("GET outside the prefix = %v, want NOPERM", err)
	}
	if err := orch.Do(ctx, orch.B().Publish().Channel(prefix+"wake:1").Message("x").Build()).Error(); err != nil {
		t.Errorf("PUBLISH under the prefix: %v", err)
	}
	if err := orch.Do(ctx, orch.B().Publish().Channel("elsewhere").Message("x").Build()).Error(); !isNoPerm(err) {
		t.Errorf("PUBLISH outside the prefix = %v, want NOPERM", err)
	}

	// Commands the service never uses stay refused even on its own keys. They
	// are checked with ACL DRYRUN from the admin connection, so that a wrong
	// rule can never make this test run them on the shared Valkey.
	refused := [][]string{
		{"ACL", "SETUSER", "test-never-created-" + suffix, "on"},
		{"CONFIG", "SET", "maxmemory-policy", "noeviction"},
		{"FLUSHALL"},
		{"KEYS", prefix + "*"},
	}
	for _, cmd := range refused {
		args := append([]string{user}, cmd...)
		verdict, err := admin.Do(ctx, admin.B().Arbitrary("ACL", "DRYRUN").Args(args...).Build()).ToString()
		if err != nil {
			t.Fatalf("ACL DRYRUN %s: %v", cmd[0], err)
		}
		if verdict == "OK" {
			t.Errorf("%s is allowed for the orchestrator user, want it refused", cmd[0])
		}
	}
	// What the service does use still works under the prefix.
	if err := orch.Do(ctx, orch.B().Get().Key(own).Build()).Error(); err != nil {
		t.Errorf("GET under the prefix: %v", err)
	}
	if err := orch.Do(ctx, orch.B().Scan().Cursor(0).Match(prefix+"*").Count(100).Build()).Error(); err != nil {
		t.Errorf("SCAN: %v", err)
	}
	script := valkey.NewLuaScript(`return redis.call('GET', KEYS[1])`)
	if err := script.Exec(ctx, orch, []string{own}, nil).Error(); err != nil {
		t.Errorf("EVALSHA/EVAL on a key under the prefix: %v", err)
	}
}
