package config

import (
	"strings"
	"testing"
)

func TestRefusesDevWithPublicHostname(t *testing.T) {
	cases := []struct {
		name      string
		env       string
		publicURL string
		wantErr   bool
	}{
		{"dev with a public hostname is refused", "dev", "https://yumdrake.example.com", true},
		{"dev on localhost is allowed", "dev", "http://localhost:18280", false},
		{"dev on 127.0.0.1 is allowed", "dev", "http://127.0.0.1:18280", false},
		{"prod with a public hostname is allowed", "prod", "https://yumdrake.example.com", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := requiredEnv()
			env["YUMDRAKE_ENV"] = tc.env
			env["YUMDRAKE_PUBLIC_URL"] = tc.publicURL
			_, err := LoadOrchestrator(envFrom(env))
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "YUMDRAKE_ENV") {
					t.Fatalf("error = %v, want one naming YUMDRAKE_ENV", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("error = %v, want none", err)
			}
		})
	}
}
