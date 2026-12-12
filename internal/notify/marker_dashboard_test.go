package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	"github.com/aws/smithy-go"
)

// fakeDashboards is an in-memory CloudWatch dashboard that counts puts. getErr
// and putErr make a call fail; lose makes a put report success but keep the old body.
type fakeDashboards struct {
	body   string
	puts   int
	getErr error
	putErr error
	lose   bool
}

func (f *fakeDashboards) GetDashboard(ctx context.Context, in *cloudwatch.GetDashboardInput, opts ...func(*cloudwatch.Options)) (*cloudwatch.GetDashboardOutput, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	return &cloudwatch.GetDashboardOutput{DashboardBody: aws.String(f.body)}, nil
}

func (f *fakeDashboards) PutDashboard(ctx context.Context, in *cloudwatch.PutDashboardInput, opts ...func(*cloudwatch.Options)) (*cloudwatch.PutDashboardOutput, error) {
	f.puts++
	if f.putErr != nil {
		return nil, f.putErr
	}
	if !f.lose {
		f.body = aws.ToString(in.DashboardBody)
	}
	return &cloudwatch.PutDashboardOutput{}, nil
}

func dashboardMarker(day int, restore bool) Marker {
	return Marker{
		Restore: restore, Service: "api", Version: "1.4.2", RunID: 45,
		RunURL: "https://yd.example/runs/45", At: time.Date(2026, 12, day, 10, 0, 0, 0, time.UTC),
	}
}

// widgetAt decodes a dashboard body and returns its i-th widget.
func widgetAt(t *testing.T, body []byte, i int) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	widgets, _ := doc["widgets"].([]any)
	if i >= len(widgets) {
		t.Fatalf("widget %d missing from %s", i, body)
	}
	return widgets[i].(map[string]any)
}

// verticalLabels returns the label and value of each vertical annotation of a widget, in order.
func verticalLabels(widget map[string]any) []string {
	props, _ := widget["properties"].(map[string]any)
	annotations, _ := props["annotations"].(map[string]any)
	vertical, _ := annotations["vertical"].([]any)
	var out []string
	for _, item := range vertical {
		obj := item.(map[string]any)
		out = append(out, obj["label"].(string)+" @ "+obj["value"].(string))
	}
	return out
}

func TestAddDashboardAnnotationAddsToTimeSeriesWidgets(t *testing.T) {
	body := `{"widgets":[
		{"type":"metric","properties":{"view":"timeSeries","metrics":[]}},
		{"type":"metric","properties":{"metrics":[]}},
		{"type":"metric","properties":{"view":"singleValue","metrics":[]}},
		{"type":"text","properties":{"markdown":"hi"}}]}`
	m := dashboardMarker(12, false)

	out, changed, err := AddDashboardAnnotation([]byte(body), m, 0)
	if err != nil || !changed {
		t.Fatalf("AddDashboardAnnotation = changed %v, err %v; want changed", changed, err)
	}
	want := "[yumdrake] " + m.Title() + " @ 2026-12-12T10:00:00Z"
	for _, i := range []int{0, 1} {
		if got := verticalLabels(widgetAt(t, out, i)); !reflect.DeepEqual(got, []string{want}) {
			t.Errorf("widget %d vertical = %q, want the marker", i, got)
		}
	}
	for _, i := range []int{2, 3} {
		if _, has := widgetAt(t, out, i)["properties"].(map[string]any)["annotations"]; has {
			t.Errorf("widget %d got an annotation; it is not a time series", i)
		}
	}
}

func TestAddDashboardAnnotationKeepsOtherFields(t *testing.T) {
	body := `{"start":"-PT6H","periodOverride":"inherit","widgets":[
		{"type":"metric","x":0,"y":3,"width":12,"height":6,"properties":{"view":"timeSeries","period":60,"ratio":1.50,
			"annotations":{"horizontal":[{"label":"SLO","value":250}],"vertical":[{"label":"Maintenance","value":"2026-12-01T00:00:00Z"}]}}}]}`
	var before map[string]any
	if err := json.Unmarshal([]byte(body), &before); err != nil {
		t.Fatal(err)
	}

	out, changed, err := AddDashboardAnnotation([]byte(body), dashboardMarker(12, false), 0)
	if err != nil || !changed {
		t.Fatalf("AddDashboardAnnotation = changed %v, err %v; want changed", changed, err)
	}
	if !strings.Contains(string(out), "1.50") {
		t.Errorf("number 1.50 lost its text in %s", out)
	}
	var after map[string]any
	if err := json.Unmarshal(out, &after); err != nil {
		t.Fatal(err)
	}
	if after["start"] != "-PT6H" || after["periodOverride"] != "inherit" {
		t.Errorf("top-level fields changed: %v", after)
	}
	widget := widgetAt(t, out, 0)
	original := before["widgets"].([]any)[0].(map[string]any)
	for _, key := range []string{"type", "x", "y", "width", "height"} {
		if !reflect.DeepEqual(widget[key], original[key]) {
			t.Errorf("widget %s = %v, want %v", key, widget[key], original[key])
		}
	}
	props := widget["properties"].(map[string]any)
	originalProps := original["properties"].(map[string]any)
	if !reflect.DeepEqual(props["annotations"].(map[string]any)["horizontal"], originalProps["annotations"].(map[string]any)["horizontal"]) {
		t.Errorf("horizontal annotations changed")
	}
	if got := verticalLabels(widget); len(got) != 2 || !strings.HasPrefix(got[0], "Maintenance @ ") {
		t.Errorf("vertical = %q, want the Maintenance annotation kept first and the marker after it", got)
	}
}

func TestAddDashboardAnnotationIsIdempotent(t *testing.T) {
	body := []byte(`{"widgets":[{"type":"metric","properties":{"view":"timeSeries"}}]}`)
	m := dashboardMarker(12, false)

	first, changed, err := AddDashboardAnnotation(body, m, 0)
	if err != nil || !changed {
		t.Fatalf("first call = changed %v, err %v; want changed", changed, err)
	}
	second, changed, err := AddDashboardAnnotation(first, m, 0)
	if err != nil || changed || second != nil {
		t.Errorf("second call = changed %v, body %s, err %v; want no change and no body", changed, second, err)
	}
}

func TestAddDashboardAnnotationKeepsTheNewestOwned(t *testing.T) {
	ownedItem := func(day int) string {
		return fmt.Sprintf(`{"label":"[yumdrake] Deploy api · run %d","value":"2026-12-%02dT10:00:00Z"}`, day, day)
	}
	notOwned := func(label string) string {
		return fmt.Sprintf(`{"label":%q,"value":"2026-12-01T00:00:00Z"}`, label)
	}
	vertical := strings.Join([]string{
		ownedItem(1), notOwned("Maintenance"), ownedItem(2), ownedItem(3), notOwned("Freeze"), ownedItem(4), ownedItem(5),
	}, ",")
	body := `{"widgets":[{"type":"metric","properties":{"view":"timeSeries","annotations":{"vertical":[` + vertical + `]}}}]}`

	out, changed, err := AddDashboardAnnotation([]byte(body), dashboardMarker(6, false), 3)
	if err != nil || !changed {
		t.Fatalf("AddDashboardAnnotation = changed %v, err %v; want changed", changed, err)
	}
	got := verticalLabels(widgetAt(t, out, 0))
	want := []string{
		"Maintenance @ 2026-12-01T00:00:00Z",
		"Freeze @ 2026-12-01T00:00:00Z",
		"[yumdrake] Deploy api · run 4 @ 2026-12-04T10:00:00Z",
		"[yumdrake] Deploy api · run 5 @ 2026-12-05T10:00:00Z",
		"[yumdrake] " + dashboardMarker(6, false).Title() + " @ 2026-12-06T10:00:00Z",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("vertical after pruning:\n got %q\nwant %q", got, want)
	}
}

// A marker delivered late, older than every annotation the widget keeps, would
// prune itself; the dashboard is then left as it is, so the check after a put
// does not retry it until it is given up.
func TestAddDashboardAnnotationSkipsAMarkerOlderThanTheKeptOnes(t *testing.T) {
	owned := `{"label":"[yumdrake] Deploy api · run 8","value":"2026-12-08T10:00:00Z"},{"label":"[yumdrake] Deploy api · run 9","value":"2026-12-09T10:00:00Z"}`
	body := `{"widgets":[{"type":"metric","properties":{"view":"timeSeries","annotations":{"vertical":[` + owned + `]}}}]}`

	out, changed, err := AddDashboardAnnotation([]byte(body), dashboardMarker(6, false), 2)
	if err != nil || changed || out != nil {
		t.Fatalf("AddDashboardAnnotation = %s, changed %v, err %v; want no change", out, changed, err)
	}
}

func TestAddDashboardAnnotationColoursRestores(t *testing.T) {
	body := []byte(`{"widgets":[{"type":"metric","properties":{"view":"timeSeries"}}]}`)
	cases := map[bool]string{false: deployColor, true: restoreColor}
	for restore, want := range cases {
		out, _, err := AddDashboardAnnotation(body, dashboardMarker(12, restore), 0)
		if err != nil {
			t.Fatal(err)
		}
		item := widgetAt(t, out, 0)["properties"].(map[string]any)["annotations"].(map[string]any)["vertical"].([]any)[0].(map[string]any)
		if item["color"] != want {
			t.Errorf("restore=%v colour = %v, want %s", restore, item["color"], want)
		}
	}
}

func TestAddDashboardAnnotationRefusesBadBodies(t *testing.T) {
	for _, body := range []string{"not json", `{"widgets": 3}`, `[]`} {
		if _, changed, err := AddDashboardAnnotation([]byte(body), dashboardMarker(12, false), 0); err == nil {
			t.Errorf("body %q: no error (changed %v)", body, changed)
		}
	}
}

func dashboardSinkFor(f *fakeDashboards) DashboardSink {
	return DashboardSink{Clients: func(ctx context.Context, account string) (DashboardAPI, error) { return f, nil }}
}

func dashboardRow(m Marker) MarkerRow {
	return MarkerRow{Target: MarkerTargetDashboard, Marker: m, Account: "688227187804", Dashboard: "api-prod"}
}

const oneTimeSeriesWidget = `{"widgets":[{"type":"metric","properties":{"view":"timeSeries","metrics":[]}}]}`

func TestDashboardSinkPutsAndChecks(t *testing.T) {
	f := &fakeDashboards{body: oneTimeSeriesWidget}
	m := dashboardMarker(12, false)

	if err := dashboardSinkFor(f).Send(context.Background(), dashboardRow(m)); err != nil {
		t.Fatalf("Send = %v, want nil", err)
	}
	if f.puts != 1 {
		t.Errorf("puts = %d, want 1", f.puts)
	}
	want := "[yumdrake] " + m.Title() + " @ 2026-12-12T10:00:00Z"
	if got := verticalLabels(widgetAt(t, []byte(f.body), 0)); !reflect.DeepEqual(got, []string{want}) {
		t.Errorf("dashboard vertical = %q, want the marker", got)
	}
}

func TestDashboardSinkSkipsThePutWhenNothingChanges(t *testing.T) {
	f := &fakeDashboards{body: oneTimeSeriesWidget}
	sink := dashboardSinkFor(f)
	row := dashboardRow(dashboardMarker(12, false))

	if err := sink.Send(context.Background(), row); err != nil {
		t.Fatalf("first Send = %v", err)
	}
	if err := sink.Send(context.Background(), row); err != nil {
		t.Fatalf("second Send = %v, want nil", err)
	}
	if f.puts != 1 {
		t.Errorf("puts = %d, want 1: the second send changes nothing", f.puts)
	}
}

func TestDashboardSinkMapsErrors(t *testing.T) {
	apiError := func(code string) error { return &smithy.GenericAPIError{Code: code, Message: "boom"} }
	cases := []struct {
		name      string
		getErr    error
		putErr    error
		code      string
		permanent bool
	}{
		{name: "dashboard missing", getErr: apiError("ResourceNotFound"), code: "dashboard not found", permanent: true},
		{name: "access denied", getErr: apiError("AccessDenied"), code: "access denied", permanent: true},
		{name: "throttled", getErr: apiError("Throttling"), code: "could not reach CloudWatch"},
		{name: "put refused", putErr: apiError("InvalidParameterInput"), code: "dashboard refused the change", permanent: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeDashboards{body: oneTimeSeriesWidget, getErr: tc.getErr, putErr: tc.putErr}
			err := dashboardSinkFor(f).Send(context.Background(), dashboardRow(dashboardMarker(12, false)))
			var me *MarkerError
			if !errors.As(err, &me) {
				t.Fatalf("Send = %v, want a *MarkerError", err)
			}
			if me.Code != tc.code || me.Permanent != tc.permanent {
				t.Errorf("got code %q permanent %v, want %q permanent %v", me.Code, me.Permanent, tc.code, tc.permanent)
			}
		})
	}
}

func TestDashboardSinkRetriesWhenTheAnnotationIsLost(t *testing.T) {
	f := &fakeDashboards{body: oneTimeSeriesWidget, lose: true}

	err := dashboardSinkFor(f).Send(context.Background(), dashboardRow(dashboardMarker(12, false)))
	var me *MarkerError
	if !errors.As(err, &me) {
		t.Fatalf("Send = %v, want a *MarkerError", err)
	}
	if me.Code != "changed by someone else" || me.Permanent {
		t.Errorf("got code %q permanent %v, want a retryable %q", me.Code, me.Permanent, "changed by someone else")
	}
}

func TestDashboardSinkClientErrorIsRetryable(t *testing.T) {
	sink := DashboardSink{Clients: func(ctx context.Context, account string) (DashboardAPI, error) {
		return nil, errors.New("no credentials")
	}}

	err := sink.Send(context.Background(), dashboardRow(dashboardMarker(12, false)))
	var me *MarkerError
	if !errors.As(err, &me) {
		t.Fatalf("Send = %v, want a *MarkerError", err)
	}
	if me.Code != "could not reach CloudWatch" || me.Permanent {
		t.Errorf("got code %q permanent %v, want a retryable could not reach CloudWatch", me.Code, me.Permanent)
	}
}

// blockingDashboards never answers a read until its context is done.
type blockingDashboards struct{ fakeDashboards }

func (blockingDashboards) GetDashboard(ctx context.Context, in *cloudwatch.GetDashboardInput, opts ...func(*cloudwatch.Options)) (*cloudwatch.GetDashboardOutput, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestDashboardSinkGivesUpASlowCall(t *testing.T) {
	sink := DashboardSink{
		Clients: func(context.Context, string) (DashboardAPI, error) { return &blockingDashboards{}, nil },
		Timeout: 50 * time.Millisecond,
	}
	start := time.Now()
	err := sink.Send(context.Background(), dashboardRow(dashboardMarker(12, false)))
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Send took %v, want it to give up at the 50ms timeout", elapsed)
	}
	var me *MarkerError
	if !errors.As(err, &me) {
		t.Fatalf("Send = %v, want a *MarkerError", err)
	}
	if me.Code != "could not reach CloudWatch" || me.Permanent {
		t.Errorf("got code %q permanent %v, want a retryable could not reach CloudWatch", me.Code, me.Permanent)
	}
}
