package resumestate

import (
	"errors"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/awsx"
)

func TestRecordRoundTrips(t *testing.T) {
	cases := map[string]Record{
		"count only":      {Count: 3, RunID: 1042},
		"with scaling":    {Count: 3, RunID: 1042, Scaling: &Scaling{Min: 2, Max: 10}},
		"all suspended":   {Count: 1, RunID: 7, Scaling: &Scaling{Min: 0, Max: 1, SuspendedScaleIn: true, SuspendedScaleOut: true, SuspendedSchedule: true}},
		"only scheduled":  {Count: 5, RunID: 9, Scaling: &Scaling{Min: 5, Max: 5, SuspendedSchedule: true}},
		"largest numbers": {Count: maxCount, RunID: 999999999999, Scaling: &Scaling{Min: maxCount, Max: maxCount, SuspendedScaleIn: true}},
	}
	for name, want := range cases {
		t.Run(name, func(t *testing.T) {
			value, err := EncodeRecord(want)
			if err != nil {
				t.Fatal(err)
			}
			got, err := DecodeRecord(value)
			if err != nil {
				t.Fatalf("decode %q: %v", value, err)
			}
			if got.Count != want.Count || got.RunID != want.RunID || (got.Scaling == nil) != (want.Scaling == nil) ||
				(want.Scaling != nil && *got.Scaling != *want.Scaling) {
				t.Fatalf("round trip of %q gave %+v with scaling %+v", value, got, got.Scaling)
			}
		})
	}
}

func TestEncodedRecordHasTheDocumentedShape(t *testing.T) {
	got, err := EncodeRecord(Record{Count: 3, RunID: 1042, Scaling: &Scaling{Min: 2, Max: 10}})
	if err != nil || got != "count=3/min=2/max=10/suspended=000/run=1042" {
		t.Fatalf("got %q, %v", got, err)
	}
	got, err = EncodeRecord(Record{Count: 3, RunID: 1042, Scaling: &Scaling{Min: 0, Max: 10, SuspendedScaleOut: true}})
	if err != nil || got != "count=3/min=0/max=10/suspended=010/run=1042" {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestEncodedRecordUsesOnlyCharactersEcsAllowsAndStaysShort(t *testing.T) {
	value, err := EncodeRecord(Record{Count: maxCount, RunID: 1 << 50, Scaling: &Scaling{Min: maxCount, Max: maxCount, SuspendedScaleIn: true}})
	if err != nil {
		t.Fatal(err)
	}
	// ECS allows letters, digits, spaces and + - = . _ : / @ in tag values, 256 at most.
	for _, r := range value {
		if !strings.ContainsRune("abcdefghijklmnopqrstuvwxyz0123456789 +-=._:/@", r) {
			t.Errorf("%q contains %q, which ECS tag values do not allow", value, r)
		}
	}
	if len(value) > 256 {
		t.Errorf("%d characters is more than a tag value can hold", len(value))
	}
}

func TestDecodeRecordRefusesMalformedValues(t *testing.T) {
	for name, value := range map[string]string{
		"empty":                    "",
		"not a record":             "hello",
		"no run":                   "count=3",
		"count missing":            "min=1/max=2/suspended=000/run=5",
		"fields out of order":      "run=5/count=3",
		"scaling out of order":     "count=3/max=10/min=2/suspended=000/run=5",
		"min without the rest":     "count=3/min=2/run=5",
		"extra field":              "count=3/color=red/run=5",
		"four fields":              "count=3/min=2/max=3/run=5",
		"trailing slash":           "count=3/run=5/",
		"duplicate count":          "count=3/count=4",
		"zero count":               "count=0/run=5",
		"negative count":           "count=-3/run=5",
		"leading zero":             "count=03/run=5",
		"plus sign":                "count=+3/run=5",
		"space in number":          "count=3 /run=5",
		"not a number":             "count=three/run=5",
		"huge number":              "count=99999999999999999999/run=5",
		"count above the limit":    "count=1000001/run=5",
		"zero run":                 "count=3/run=0",
		"min above max":            "count=3/min=5/max=2/suspended=000/run=5",
		"suspended too short":      "count=3/min=1/max=2/suspended=00/run=5",
		"suspended too long":       "count=3/min=1/max=2/suspended=0000/run=5",
		"suspended not binary":     "count=3/min=1/max=2/suspended=002/run=5",
		"value without equals":     "count=3/min/run=5",
		"longer than a tag allows": "count=3/run=" + strings.Repeat("1", 300),
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := DecodeRecord(value); err == nil || !errors.Is(err, ErrBadRecord) {
				t.Fatalf("DecodeRecord(%q) = %+v, %v; want ErrBadRecord", value, got, err)
			}
		})
	}
}

func TestEncodeRecordRefusesWhatDecodeWouldRefuse(t *testing.T) {
	for name, r := range map[string]Record{
		"no count":      {RunID: 1},
		"no run":        {Count: 1},
		"min above max": {Count: 1, RunID: 1, Scaling: &Scaling{Min: 3, Max: 2}},
		"negative min":  {Count: 1, RunID: 1, Scaling: &Scaling{Min: -1, Max: 2}},
	} {
		if _, err := EncodeRecord(r); !errors.Is(err, ErrBadRecord) {
			t.Errorf("%s: err = %v, want ErrBadRecord", name, err)
		}
	}
}

func TestScalableTargetIdentityComesFromTheServiceARN(t *testing.T) {
	ref, err := awsx.ParseECSService("arn:aws:ecs:eu-west-1:111111111111:service/prod-cluster/web-api")
	if err != nil {
		t.Fatal(err)
	}
	if got := ScalableTargetID(ref); got != "service/prod-cluster/web-api" {
		t.Errorf("ScalableTargetID = %q", got)
	}
}
