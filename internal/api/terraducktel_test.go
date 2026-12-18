package api

import "testing"

func TestTerraDuckTelURLProblem(t *testing.T) {
	t.Parallel()
	for url, wantOK := range map[string]bool{
		"https://tdt.example.com":         true,
		"https://10.0.0.5:8443/base":      true,
		"http://localhost:8080":           true,
		"http://127.0.0.1:8080":           true,
		"http://127.9.9.9":                true,
		"http://[::1]:8080":               true,
		"http://tdt.example.com":          false,
		"http://10.0.0.5":                 false,
		"ftp://localhost":                 false,
		"https://user:pw@tdt.example.com": false,
		"https://tdt.example.com?x=1":     false,
		"https://tdt.example.com#frag":    false,
		"https://":                        false,
		"tdt.example.com":                 false,
		"":                                false,
	} {
		if got := terraDuckTelURLProblem(url) == ""; got != wantOK {
			t.Errorf("terraDuckTelURLProblem(%q) ok = %v; want %v", url, got, wantOK)
		}
	}
}

func TestTerraDuckTelKeyProblem(t *testing.T) {
	t.Parallel()
	for key, wantOK := range map[string]bool{
		"tdt_abcdef0123": true,
		"":               false,
		"abcdef0123":     false,
		"tdt_":           false,
		"tdt_ab cd":      false,
	} {
		if got := terraDuckTelKeyProblem(key) == ""; got != wantOK {
			t.Errorf("terraDuckTelKeyProblem(%q) ok = %v; want %v", key, got, wantOK)
		}
	}
}

func TestTerraDuckTelLabelsDedupedAndChecked(t *testing.T) {
	t.Parallel()
	got, problem := cleanTerraDuckTelLabels([]string{"prod", "dev", "prod"})
	if problem != "" || len(got) != 2 || got[0] != "dev" || got[1] != "prod" {
		t.Fatalf("labels = %v, %q; want [dev prod]", got, problem)
	}
	if _, problem := cleanTerraDuckTelLabels([]string{"Prod"}); problem == "" {
		t.Fatal("an upper case label was accepted")
	}
	if got, problem := cleanTerraDuckTelLabels(nil); problem != "" || got == nil || len(got) != 0 {
		t.Fatalf("nil labels = %#v, %q; want empty non-nil", got, problem)
	}
}
