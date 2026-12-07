package route53record

import (
	"context"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	"github.com/aws/aws-sdk-go-v2/service/route53/types"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/steps/route53record/route53recordtest"
)

// Review focus 1: nothing of a record is dropped or altered on the way through the SDK types.

func TestRoundTripKeepsEveryFieldOfAWeightedRecord(t *testing.T) {
	in := weighted("blue", 70, "10.0.0.1")
	rec, unsupported := fromSDK(in)
	if unsupported != "" {
		t.Fatalf("unsupported = %q", unsupported)
	}
	if rec.SetIdentifier != "blue" || *rec.Weight != 70 || *rec.TTL != 60 || rec.HealthCheckID != "hc-1" || len(rec.Values) != 2 {
		t.Fatalf("rec = %+v", rec)
	}
	out := toSDK(aws.ToString(in.Name), "A", rec)
	if got, want := bytesOf(out), bytesOf(in); got != want {
		t.Errorf("round trip changed the record:\n got %s\nwant %s", got, want)
	}
}

func TestRoundTripKeepsEveryFieldOfAnAliasRecord(t *testing.T) {
	for _, evaluate := range []bool{true, false} {
		in := aliasRecord(aliasOld, evaluate)
		rec, _ := fromSDK(in)
		if rec.AliasTarget == nil || rec.AliasTarget.EvaluateTargetHealth != evaluate || rec.AliasTarget.HostedZoneID != "Z215JYRZR1TBD5" || rec.AliasTarget.DNSName != aliasOld {
			t.Fatalf("rec = %+v", rec)
		}
		if got, want := bytesOf(toSDK(aws.ToString(in.Name), "A", rec)), bytesOf(in); got != want {
			t.Errorf("evaluate %v: got %s want %s", evaluate, got, want)
		}
	}
}

func TestOnlyTheWeightDiffersBetweenTheDeletedAndTheCreatedRecord(t *testing.T) {
	rec, _ := fromSDK(weighted("blue", 100, "10.0.0.1"))
	after := withWeight(rec, 0)
	deleted, created := toSDK("app.example.com.", "A", rec), toSDK("app.example.com.", "A", after)
	if *created.Weight != 0 {
		t.Fatal("weight not changed")
	}
	created.Weight = deleted.Weight
	if bytesOf(created) != bytesOf(deleted) {
		t.Errorf("more than the weight differs: %s vs %s", bytesOf(created), bytesOf(deleted))
	}
}

func TestOnlyTheAliasTargetDiffersBetweenTheDeletedAndTheCreatedRecord(t *testing.T) {
	rec, _ := fromSDK(aliasRecord(aliasOld, true))
	after := rec
	after.AliasTarget = &manifest.Route53Alias{DNSName: aliasNew, HostedZoneID: rec.AliasTarget.HostedZoneID, EvaluateTargetHealth: true}
	if rec.AliasTarget.DNSName != aliasOld {
		t.Fatal("the pin shares its alias target with the copy")
	}
	deleted, created := toSDK("app.example.com.", "A", rec), toSDK("app.example.com.", "A", after)
	created.AliasTarget.DNSName = deleted.AliasTarget.DNSName
	if bytesOf(created) != bytesOf(deleted) {
		t.Errorf("more than the target differs")
	}
}

func TestARecordWithAnotherRoutingPolicyIsReportedAsUnsupported(t *testing.T) {
	cases := map[string]func(*types.ResourceRecordSet){
		"region":   func(r *types.ResourceRecordSet) { r.Region = types.ResourceRecordSetRegionEuWest1 },
		"failover": func(r *types.ResourceRecordSet) { r.Failover = types.ResourceRecordSetFailoverPrimary },
		"geo":      func(r *types.ResourceRecordSet) { r.GeoLocation = &types.GeoLocation{CountryCode: aws.String("DE")} },
		"multi":    func(r *types.ResourceRecordSet) { r.MultiValueAnswer = aws.Bool(true) },
		"traffic":  func(r *types.ResourceRecordSet) { r.TrafficPolicyInstanceId = aws.String("tp-1") },
	}
	for name, mutate := range cases {
		rrs := weighted("blue", 1, "10.0.0.1")
		mutate(&rrs)
		if _, unsupported := fromSDK(rrs); unsupported == "" {
			t.Errorf("%s: not reported", name)
		}
	}
}

func bytesOf(rrs types.ResourceRecordSet) string { return route53recordtest.Bytes(rrs) }

// route53Server answers like Route 53 for one weighted set and records the batch it receives.
type route53Server struct {
	*httptest.Server
	mu    sync.Mutex
	batch []byte
}

func newRoute53Server(t *testing.T, records ...types.ResourceRecordSet) *route53Server {
	t.Helper()
	s := &route53Server{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		w.Header().Set("Content-Type", "text/xml")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/rrset"):
			var b strings.Builder
			b.WriteString(`<?xml version="1.0"?><ListResourceRecordSetsResponse xmlns="https://route53.amazonaws.com/doc/2013-04-01/"><ResourceRecordSets>`)
			for _, rrs := range records {
				b.WriteString(recordXML(rrs))
			}
			b.WriteString(`</ResourceRecordSets><IsTruncated>false</IsTruncated><MaxItems>100</MaxItems></ListResourceRecordSetsResponse>`)
			_, _ = io.WriteString(w, b.String())
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/rrset"):
			s.batch, _ = io.ReadAll(r.Body)
			_, _ = io.WriteString(w, `<?xml version="1.0"?><ChangeResourceRecordSetsResponse xmlns="https://route53.amazonaws.com/doc/2013-04-01/"><ChangeInfo><Id>/change/C9</Id><Status>PENDING</Status><SubmittedAt>2026-12-07T10:00:00Z</SubmittedAt></ChangeInfo></ChangeResourceRecordSetsResponse>`)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/change/C9"):
			_, _ = io.WriteString(w, `<?xml version="1.0"?><GetChangeResponse xmlns="https://route53.amazonaws.com/doc/2013-04-01/"><ChangeInfo><Id>/change/C9</Id><Status>INSYNC</Status><SubmittedAt>2026-12-07T10:00:00Z</SubmittedAt></ChangeInfo></GetChangeResponse>`)
		default:
			t.Logf("unexpected %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func recordXML(rrs types.ResourceRecordSet) string {
	var b strings.Builder
	b.WriteString("<ResourceRecordSet><Name>" + aws.ToString(rrs.Name) + "</Name><Type>" + string(rrs.Type) + "</Type>")
	if rrs.SetIdentifier != nil {
		b.WriteString("<SetIdentifier>" + *rrs.SetIdentifier + "</SetIdentifier>")
	}
	if rrs.Weight != nil {
		b.WriteString("<Weight>" + itoa(*rrs.Weight) + "</Weight>")
	}
	if rrs.TTL != nil {
		b.WriteString("<TTL>" + itoa(*rrs.TTL) + "</TTL>")
	}
	if len(rrs.ResourceRecords) > 0 {
		b.WriteString("<ResourceRecords>")
		for _, v := range rrs.ResourceRecords {
			b.WriteString("<ResourceRecord><Value>" + aws.ToString(v.Value) + "</Value></ResourceRecord>")
		}
		b.WriteString("</ResourceRecords>")
	}
	if rrs.HealthCheckId != nil {
		b.WriteString("<HealthCheckId>" + *rrs.HealthCheckId + "</HealthCheckId>")
	}
	b.WriteString("</ResourceRecordSet>")
	return b.String()
}

// The real SDK client sends the DELETE as it read the record and the CREATE with only the weight changed.
func TestTheRealClientSendsTheDeleteExactlyAsReadAndTheCreateWithOnlyTheWeightChanged(t *testing.T) {
	blue, green := weighted("blue", 100, "10.0.0.1"), weighted("green", 0, "10.0.0.2")
	server := newRoute53Server(t, blue, green)
	f := newFixture(t)
	f.plan.Route53.SetIdentifiers = []string{"blue", "green"}
	f.plan.Route53.Others = nil
	f.adjust = func(d *Deps) {
		d.API = nil
		d.Options = awsx.Options{EndpointURL: server.URL}
		d.AWS = func(context.Context, string, string, string) (aws.Config, error) {
			return aws.Config{Region: "us-east-1", Credentials: credentials.NewStaticCredentialsProvider("AKIDTEST", "secrettest", "")}, nil
		}
	}
	out := f.run(1)
	f.want(out, "succeeded")
	var batch struct {
		Comment string `xml:"ChangeBatch>Comment"`
		Changes []struct {
			Action string `xml:"Action"`
			Record struct {
				Name          string   `xml:"Name"`
				Type          string   `xml:"Type"`
				SetIdentifier string   `xml:"SetIdentifier"`
				Weight        string   `xml:"Weight"`
				TTL           string   `xml:"TTL"`
				Values        []string `xml:"ResourceRecords>ResourceRecord>Value"`
				HealthCheckID string   `xml:"HealthCheckId"`
			} `xml:"ResourceRecordSet"`
		} `xml:"ChangeBatch>Changes>Change"`
	}
	if err := xml.Unmarshal(server.batch, &batch); err != nil {
		t.Fatalf("%v\n%s", err, server.batch)
	}
	if len(batch.Changes) != 4 || batch.Comment != "yumdrake run #77, step shift-dns" {
		t.Fatalf("batch = %+v\n%s", batch, server.batch)
	}
	del, cre := batch.Changes[0], batch.Changes[1]
	if del.Action != "DELETE" || cre.Action != "CREATE" {
		t.Fatalf("actions = %s %s", del.Action, cre.Action)
	}
	if del.Record.Weight != "100" || del.Record.TTL != "60" || del.Record.HealthCheckID != "hc-1" || del.Record.SetIdentifier != "blue" || len(del.Record.Values) != 2 || del.Record.Type != "A" {
		t.Errorf("DELETE = %+v", del.Record)
	}
	same := cre.Record
	same.Weight = "100"
	if cre.Record.Weight != "0" || !equalXMLRecords(same, del.Record) {
		t.Errorf("CREATE = %+v differs from DELETE = %+v by more than the weight", cre.Record, del.Record)
	}
	if strings.Contains(string(server.batch), "UPSERT") {
		t.Error("an UPSERT was sent")
	}
}

func equalXMLRecords(a, b any) bool { return sprint(a) == sprint(b) }

var _ = route53.Options{}
