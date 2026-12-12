package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"
	"github.com/aws/smithy-go"
)

const (
	// dashboardLabelPrefix marks the vertical annotations Yumdrake owns. Yumdrake
	// never changes or removes an annotation without it.
	dashboardLabelPrefix = "[yumdrake] "
	deployColor          = "#2ca02c"
	restoreColor         = "#ff7f0e"
	// DefaultDashboardKeep is how many Yumdrake annotations a widget keeps when
	// the sink does not say otherwise.
	DefaultDashboardKeep = 20
	// defaultDashboardTimeout bounds one Send when the sink does not say otherwise.
	defaultDashboardTimeout = 25 * time.Second
)

// AddDashboardAnnotation adds the marker as a vertical annotation to each
// time-series metric widget of a CloudWatch dashboard body. A widget keeps at
// most keep Yumdrake annotations (DefaultDashboardKeep when keep is 0 or less),
// removing the oldest. Everything else in the body is kept. It returns nil and
// false when no widget changed, so the caller can skip the put.
func AddDashboardAnnotation(body []byte, m Marker, keep int) (updated []byte, changed bool, err error) {
	doc, err := decodeDashboard(body)
	if err != nil {
		return nil, false, err
	}
	rawWidgets, present := doc["widgets"]
	if !present {
		return nil, false, nil
	}
	widgets, ok := rawWidgets.([]any)
	if !ok {
		return nil, false, errors.New(`dashboard "widgets" is not an array`)
	}
	if keep <= 0 {
		keep = DefaultDashboardKeep
	}
	label, value, color := dashboardNote(m)
	note := map[string]any{"label": label, "value": value, "color": color}

	for _, w := range widgets {
		props, ok := timeSeriesProperties(w)
		if !ok {
			continue
		}
		if addVertical(props, note, keep) {
			changed = true
		}
	}
	if !changed {
		return nil, false, nil
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return nil, false, fmt.Errorf("encode dashboard body: %w", err)
	}
	return out, true, nil
}

// decodeDashboard reads body as one JSON object, keeping numbers as their text.
func decodeDashboard(body []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("dashboard body is not a JSON object: %w", err)
	}
	if doc == nil {
		return nil, errors.New("dashboard body is not a JSON object")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("dashboard body has data after the JSON object")
	}
	return doc, nil
}

// timeSeriesProperties returns the properties of a metric widget drawn as a
// time series (no view, or view timeSeries), and false for any other widget.
func timeSeriesProperties(w any) (map[string]any, bool) {
	widget, ok := w.(map[string]any)
	if !ok || widget["type"] != "metric" {
		return nil, false
	}
	props, ok := widget["properties"].(map[string]any)
	if !ok {
		return nil, false
	}
	if view, present := props["view"]; present && view != "timeSeries" {
		return nil, false
	}
	return props, true
}

// dashboardNote is the label, value and colour of the marker's annotation.
func dashboardNote(m Marker) (label, value, color string) {
	color = deployColor
	if m.Restore {
		color = restoreColor
	}
	return dashboardLabelPrefix + m.Title(), m.At.UTC().Format(time.RFC3339), color
}

// addVertical puts note into the widget's vertical annotations, unless one with
// the same label and value is there already. It reports whether it changed the
// widget. A widget whose annotations are not shaped as expected is left alone.
func addVertical(props map[string]any, note map[string]any, keep int) bool {
	annotations, attached := props["annotations"].(map[string]any)
	if !attached {
		if _, present := props["annotations"]; present {
			return false
		}
		annotations = map[string]any{}
	}
	var vertical []any
	if raw, present := annotations["vertical"]; present {
		list, ok := raw.([]any)
		if !ok {
			return false
		}
		vertical = list
	}
	for _, item := range vertical {
		if obj, ok := item.(map[string]any); ok && obj["label"] == note["label"] && obj["value"] == note["value"] {
			return false
		}
	}

	vertical = pruneOwned(append(append([]any{}, vertical...), note), keep)
	// The note was appended last and pruning keeps the order, so it survived only
	// if it is still last. A note older than every kept one leaves the widget as it is.
	if last, ok := vertical[len(vertical)-1].(map[string]any); !ok || last["label"] != note["label"] || last["value"] != note["value"] {
		return false
	}
	annotations["vertical"] = vertical
	props["annotations"] = annotations
	return true
}

// pruneOwned removes the Yumdrake-owned items with the oldest values until keep
// of them remain. Other items stay in their order. An owned item whose value
// does not parse counts as the oldest.
func pruneOwned(items []any, keep int) []any {
	type ownedAt struct {
		index  int
		parsed bool
		at     time.Time
	}
	var owned []ownedAt
	for i, item := range items {
		obj, ok := item.(map[string]any)
		if !ok {
			continue
		}
		label, ok := obj["label"].(string)
		if !ok || !strings.HasPrefix(label, dashboardLabelPrefix) {
			continue
		}
		value, _ := obj["value"].(string)
		at, err := time.Parse(time.RFC3339, value)
		owned = append(owned, ownedAt{index: i, parsed: err == nil, at: at})
	}
	excess := len(owned) - keep
	if excess <= 0 {
		return items
	}
	sort.SliceStable(owned, func(a, b int) bool {
		x, y := owned[a], owned[b]
		if x.parsed != y.parsed {
			return !x.parsed
		}
		return x.parsed && x.at.Before(y.at)
	})
	drop := make(map[int]bool, excess)
	for _, o := range owned[:excess] {
		drop[o.index] = true
	}
	kept := make([]any, 0, len(items)-excess)
	for i, item := range items {
		if !drop[i] {
			kept = append(kept, item)
		}
	}
	return kept
}

// hasVerticalAnnotation says whether a time-series widget of the body carries a
// vertical annotation with this label and value.
func hasVerticalAnnotation(body []byte, label, value string) bool {
	doc, err := decodeDashboard(body)
	if err != nil {
		return false
	}
	widgets, _ := doc["widgets"].([]any)
	for _, w := range widgets {
		props, ok := timeSeriesProperties(w)
		if !ok {
			continue
		}
		annotations, _ := props["annotations"].(map[string]any)
		vertical, _ := annotations["vertical"].([]any)
		for _, item := range vertical {
			if obj, ok := item.(map[string]any); ok && obj["label"] == label && obj["value"] == value {
				return true
			}
		}
	}
	return false
}

// DashboardSink adds a marker to a CloudWatch dashboard.
type DashboardSink struct {
	// Clients returns a CloudWatch client signed in to the account (discovery credentials, us-east-1).
	Clients func(ctx context.Context, account string) (DashboardAPI, error)
	// Keep is how many Yumdrake annotations a widget keeps; 0 means DefaultDashboardKeep.
	Keep int
	// Timeout bounds one Send, the sign-in and all three CloudWatch calls; 0 means 25 seconds.
	Timeout time.Duration
}

// Send reads the dashboard, adds the marker, writes the dashboard back when
// something changed, and reads it again to check the annotation is there. A
// concurrent edit that drops the annotation is retryable.
func (s DashboardSink) Send(ctx context.Context, row MarkerRow) error {
	if row.Dashboard == "" || row.Account == "" {
		return &MarkerError{Code: "bad marker", Detail: "the row has no dashboard or account", Permanent: true}
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = defaultDashboardTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	api, err := s.Clients(ctx, row.Account)
	if err != nil {
		return &MarkerError{Code: "could not reach CloudWatch", Detail: err.Error()}
	}
	name := aws.String(row.Dashboard)
	got, err := api.GetDashboard(ctx, &cloudwatch.GetDashboardInput{DashboardName: name})
	if err != nil {
		return classifyDashboardError(err)
	}
	updated, changed, err := AddDashboardAnnotation([]byte(aws.ToString(got.DashboardBody)), row.Marker, s.Keep)
	if err != nil {
		return &MarkerError{Code: "dashboard body cannot be read", Detail: err.Error(), Permanent: true}
	}
	if !changed {
		return nil
	}
	if _, err := api.PutDashboard(ctx, &cloudwatch.PutDashboardInput{DashboardName: name, DashboardBody: aws.String(string(updated))}); err != nil {
		return classifyDashboardError(err)
	}

	label, value, _ := dashboardNote(row.Marker)
	again, err := api.GetDashboard(ctx, &cloudwatch.GetDashboardInput{DashboardName: name})
	if err != nil {
		return classifyDashboardError(err)
	}
	if !hasVerticalAnnotation([]byte(aws.ToString(again.DashboardBody)), label, value) {
		return &MarkerError{Code: "changed by someone else", Detail: "the annotation was not found after the put"}
	}
	return nil
}

// classifyDashboardError maps a CloudWatch failure to a marker error. Only a
// missing or forbidden dashboard and a body CloudWatch refuses are permanent.
func classifyDashboardError(err error) *MarkerError {
	detail := err.Error()
	var notFound *types.ResourceNotFound
	if errors.As(err, &notFound) {
		return &MarkerError{Code: "dashboard not found", Detail: detail, Permanent: true}
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "ResourceNotFound", "ResourceNotFoundException", "DashboardNotFoundError":
			return &MarkerError{Code: "dashboard not found", Detail: detail, Permanent: true}
		case "AccessDenied", "AccessDeniedException":
			return &MarkerError{Code: "access denied", Detail: detail, Permanent: true}
		case "InvalidParameterInput":
			return &MarkerError{Code: "dashboard refused the change", Detail: detail, Permanent: true}
		}
	}
	return &MarkerError{Code: "could not reach CloudWatch", Detail: detail}
}
