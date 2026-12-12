package notify

import (
	"testing"
	"time"
)

func TestMarkerTitleNamesVerbServiceVersionAndRun(t *testing.T) {
	m := Marker{Service: "api", Version: "1.4.2", RunID: 45, RunURL: "https://yd.example/runs/45", At: time.Unix(0, 0)}
	if got, want := m.Title(), "Deploy api 1.4.2 · run 45 · https://yd.example/runs/45"; got != want {
		t.Errorf("Title() = %q, want %q", got, want)
	}
	m.Restore, m.Version = true, ""
	if got, want := m.Title(), "Restore api · run 45 · https://yd.example/runs/45"; got != want {
		t.Errorf("Title() = %q, want %q", got, want)
	}
}

func TestMarkerKindIsOnePerTargetServiceAndDashboard(t *testing.T) {
	m := Marker{Service: "api"}
	cases := map[string]MarkerRow{
		"marker:metric:api":             {Target: MarkerTargetMetric, Marker: m},
		"marker:coralogix:api":          {Target: MarkerTargetCoralogix, Marker: m},
		"marker:dashboard:api:api-prod": {Target: MarkerTargetDashboard, Marker: m, Dashboard: "api-prod"},
	}
	for want, row := range cases {
		if got := MarkerKind(row); got != want {
			t.Errorf("MarkerKind(%s) = %q, want %q", row.Target, got, want)
		}
		if !IsMarkerKind(want) {
			t.Errorf("IsMarkerKind(%q) = false", want)
		}
	}
	if IsMarkerKind("webhook:finished") {
		t.Error("IsMarkerKind(webhook:finished) = true")
	}
}
