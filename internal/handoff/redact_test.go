package handoff

import (
	"strings"
	"testing"
)

func TestRedactorMasksStablyAndRemovesCredentials(t *testing.T) {
	r := newRedactor()
	got := r.text("a 10.0.0.1 b 10.0.0.1 c 10.0.0.2; Authorization: Bearer abc.def.ghi; v1.2.3 billing.env")
	if !strings.Contains(got, "a ip-1 b ip-1 c ip-2") {
		t.Errorf("stable placeholders: %q", got)
	}
	if strings.Contains(got, "abc.def.ghi") {
		t.Errorf("auth header kept: %q", got)
	}
	if !strings.Contains(got, "v1.2.3") || !strings.Contains(got, "billing.env") {
		t.Errorf("versions and file names are not hosts: %q", got)
	}
}
