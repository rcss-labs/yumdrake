package backupcheck

import (
	"strings"
	"testing"
)

func TestValidateScratch(t *testing.T) {
	t.Parallel()
	const server = "postgres://u:fake-pw@db.example:5432/backups?sslmode=disable"
	const live = "postgres://u:fake-pw@other-host:5432/yumdrake_live"
	tests := []struct {
		name    string
		scratch string
		live    []string
		wantErr string // "" means accepted
	}{
		{"generated name", ScratchPrefix + "0123456789ab", []string{live}, ""},
		{"underscore first", "_scratch", nil, ""},
		{"uppercase", "Scratch", nil, "lowercase"},
		{"empty", "", nil, "lowercase"},
		{"too long", strings.Repeat("a", 64), nil, "lowercase"},
		{"longest allowed", strings.Repeat("a", 63), nil, ""},
		{"quote", `a"b`, nil, "lowercase"},
		{"postgres", "postgres", nil, "system database"},
		{"template0", "template0", nil, "system database"},
		{"template1", "template1", nil, "system database"},
		{"server database", "backups", []string{live}, "server URL"},
		{"live database on another host", "yumdrake_live", []string{live}, "live"},
		{"empty live ignored", "scratch_db", []string{"", live, ""}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := ValidateScratch(tt.scratch, server, tt.live)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("ValidateScratch(%q) = %v, want nil", tt.scratch, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("ValidateScratch(%q) = %v, want an error mentioning %q", tt.scratch, err, tt.wantErr)
			}
			for _, secret := range []string{"fake-pw", "db.example", "other-host"} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("error %q leaks %q", err, secret)
				}
			}
		})
	}
}

func TestReportCode(t *testing.T) {
	t.Parallel()
	if got := (Report{}).Code(); got != ExitPassed {
		t.Errorf("no failures: Code() = %d, want %d", got, ExitPassed)
	}
	r := Report{Failures: []Failure{{Code: ExitTableProblem}, {Code: ExitAuditBroken}}}
	if got := r.Code(); got != ExitTableProblem {
		t.Errorf("Code() = %d, want the first failure's %d", got, ExitTableProblem)
	}
}
