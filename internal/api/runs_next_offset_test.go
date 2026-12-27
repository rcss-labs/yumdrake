package api

import "testing"

func TestNextRunOffsetNeverPassesWhatTheListAccepts(t *testing.T) {
	cases := []struct {
		name      string
		offset    int
		shown     int
		moreAfter bool
		want      int // -1 for none
	}{
		{"a page with more after it", 0, 50, true, 50},
		{"the last page", 50, 10, false, -1},
		{"a page ending exactly at the largest offset", maxRunListOffset - 50, 50, true, maxRunListOffset},
		{"a page that would continue past the largest offset", maxRunListOffset - 49, 50, true, -1},
		{"a page starting at the largest offset", maxRunListOffset, 50, true, -1},
	}
	for _, tc := range cases {
		got := nextRunOffset(tc.offset, tc.shown, tc.moreAfter)
		switch {
		case tc.want == -1 && got != nil:
			t.Errorf("%s: next offset = %d, want none", tc.name, *got)
		case tc.want != -1 && (got == nil || *got != tc.want):
			t.Errorf("%s: next offset = %v, want %d", tc.name, got, tc.want)
		}
	}
}
