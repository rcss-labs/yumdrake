package resumestate

import (
	"errors"
	"strings"
	"testing"
)

func TestGroupRecordRoundTripsInTheDocumentedShape(t *testing.T) {
	cases := map[string]GroupRecord{
		"typical":       {Min: 1, Max: 4, Desired: 2, RunID: 1042},
		"all zero":      {Min: 0, Max: 0, Desired: 0, RunID: 1},
		"largest sizes": {Min: 10000, Max: 10000, Desired: 10000, RunID: 999999999999},
	}
	for name, want := range cases {
		t.Run(name, func(t *testing.T) {
			value, err := EncodeGroupRecord(want)
			if err != nil {
				t.Fatal(err)
			}
			got, err := DecodeGroupRecord(value)
			if err != nil || got != want {
				t.Fatalf("round trip of %q gave %+v, %v", value, got, err)
			}
		})
	}
	if value, _ := EncodeGroupRecord(GroupRecord{Min: 1, Max: 4, Desired: 2, RunID: 1042}); value != "min=1/max=4/desired=2/run=1042" {
		t.Errorf("encoded = %q", value)
	}
}

func TestGroupRecordRefusesWhatIsNotExactlyTheFormat(t *testing.T) {
	for name, value := range map[string]string{
		"empty":                "",
		"too long":             "min=1/max=4/desired=2/run=" + strings.Repeat("1", 300),
		"wrong order":          "max=4/min=1/desired=2/run=1",
		"missing run":          "min=1/max=4/desired=2",
		"extra field":          "min=1/max=4/desired=2/run=1/x=1",
		"not name=value":       "min=1/max=4/desired/run=1",
		"leading zero":         "min=01/max=4/desired=2/run=1",
		"sign":                 "min=-1/max=4/desired=2/run=1",
		"space":                "min=1/max= 4/desired=2/run=1",
		"letters":              "min=a/max=4/desired=2/run=1",
		"desired above max":    "min=1/max=4/desired=5/run=1",
		"desired below min":    "min=3/max=4/desired=2/run=1",
		"over the largest":     "min=1/max=10001/desired=2/run=1",
		"run zero":             "min=1/max=4/desired=2/run=0",
		"an ECS record":        "count=3/run=1",
		"same field twice":     "min=1/min=1/desired=2/run=1",
		"empty number":         "min=/max=4/desired=2/run=1",
		"huge number":          "min=1/max=4/desired=2/run=9999999999999999",
		"trailing slash":       "min=1/max=4/desired=2/run=1/",
		"uppercase field name": "Min=1/max=4/desired=2/run=1",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeGroupRecord(value); !errors.Is(err, ErrBadRecord) {
				t.Errorf("DecodeGroupRecord(%q) = %v, want ErrBadRecord", value, err)
			}
		})
	}
	for name, record := range map[string]GroupRecord{
		"min above desired": {Min: 3, Max: 4, Desired: 2, RunID: 1},
		"run zero":          {Min: 1, Max: 4, Desired: 2, RunID: 0},
		"negative":          {Min: -1, Max: 4, Desired: 2, RunID: 1},
	} {
		if _, err := EncodeGroupRecord(record); !errors.Is(err, ErrBadRecord) {
			t.Errorf("EncodeGroupRecord(%s) = %v, want ErrBadRecord", name, err)
		}
	}
}
