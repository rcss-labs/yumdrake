package app

import (
	"testing"

	"github.com/rcss-labs/yumdrake/internal/config"
)

func TestCacheOptionsCarryTheValkeyUser(t *testing.T) {
	t.Parallel()
	o := CacheOptions(config.Common{ValkeyAddr: "valkey:6379", ValkeyUsername: "runner"})
	if o.Username != "runner" {
		t.Fatalf("Username = %q, want runner", o.Username)
	}
	if o := CacheOptions(config.Common{ValkeyAddr: "valkey:6379"}); o.Username != "" {
		t.Fatalf("Username = %q with none configured, want empty", o.Username)
	}
}
