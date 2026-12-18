package app

import (
	"context"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/snyk"
	"github.com/rcss-labs/yumdrake/internal/snyk/snykfake"
)

const (
	snykTestOrg   = "0a1b2c3d-0a1b-0a1b-0a1b-0a1b2c3d4e5f"
	snykTestToken = "snyk-probe-token-123456"
)

func TestSnykProbeAtReportsTheOrganizationName(t *testing.T) {
	srv := snykfake.New(t, snykTestToken, snykTestOrg)
	srv.SetOrg(snyk.Org{ID: snykTestOrg, Name: "Acme Security", Slug: "acme"})

	name, err := snykProbeAt(context.Background(), srv.URL(), snykTestOrg, snykTestToken)
	if err != nil || name != "Acme Security" {
		t.Fatalf("probe = %q, %v; want Acme Security, nil", name, err)
	}
}

func TestSnykProbeAtKeepsTheStatusAndNeverTheToken(t *testing.T) {
	srv := snykfake.New(t, snykTestToken, snykTestOrg)
	_, err := snykProbeAt(context.Background(), srv.URL(), snykTestOrg, "wrong-token-1234567")
	if snyk.StatusOf(err) != 401 {
		t.Fatalf("probe with a wrong token = %v; want an error with status 401", err)
	}
	if err != nil && strings.Contains(err.Error(), "wrong-token-1234567") {
		t.Fatalf("the error holds the token: %v", err)
	}
	srv.FailNext("/rest/orgs", 404)
	if _, err := snykProbeAt(context.Background(), srv.URL(), snykTestOrg, snykTestToken); snyk.StatusOf(err) != 404 {
		t.Fatalf("probe of a missing org = %v; want status 404", err)
	}
}

func TestSnykProbeRefusesAnUnknownRegion(t *testing.T) {
	if _, err := SnykProbe(context.Background(), "mars", snykTestOrg, snykTestToken); err == nil {
		t.Fatal("an unknown region was accepted")
	}
}
