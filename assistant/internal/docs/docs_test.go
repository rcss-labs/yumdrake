package docs

import (
	"os"
	"strings"
	"testing"
	"testing/fstest"
)

func loadTestGuides(t *testing.T) *Index {
	t.Helper()
	index, err := Load(os.DirFS("testdata/content"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return index
}

func TestSectionsAndIDs(t *testing.T) {
	index := loadTestGuides(t)

	first, ok := index.Read("runs", "start-a-run")
	if !ok || !strings.Contains(first.Text, "Press Start") {
		t.Fatalf("start-a-run read %+v, want the first 'Start a run' section", first)
	}
	second, ok := index.Read("runs", "start-a-run-1")
	if !ok || second.Heading != "Start a run" || !strings.Contains(second.Text, "Second copy") {
		t.Fatalf("start-a-run-1 read %+v, want the second 'Start a run' section", second)
	}
	if _, ok := index.Read("faq", "whats-new-v2"); !ok {
		t.Fatal("heading \"What's new (v2)\" should have the id whats-new-v2")
	}
}

func TestSearchRanking(t *testing.T) {
	index := loadTestGuides(t)

	hits := index.Search("pass value step", 10)
	if len(hits) < 2 {
		t.Fatalf("got %d hits, want at least 2", len(hits))
	}
	if hits[0].Guide != "faq" || hits[0].Heading != "Pass value step" {
		t.Fatalf("top hit is %s / %s, want the faq section whose heading holds the terms", hits[0].Guide, hits[0].Heading)
	}
	if hits[0].Score <= hits[1].Score {
		t.Fatalf("top score %d should beat the next %d", hits[0].Score, hits[1].Score)
	}
	if got := index.Search("how do I is for and my", 10); len(got) != 0 {
		t.Fatalf("a query of only stop words returned %d hits, want none", len(got))
	}
}

func TestLinks(t *testing.T) {
	index := loadTestGuides(t)

	cases := []struct {
		guide, heading, want string
	}{
		{"runs", "start-a-run-1", "/how-to/runs#start-a-run-1"},
		{"yaml-reference", "labels", "/reference"},
		{"faq", "pass-value-step", ""},
	}
	for _, c := range cases {
		section, ok := index.Read(c.guide, c.heading)
		if !ok {
			t.Fatalf("Read(%q, %q) found nothing", c.guide, c.heading)
		}
		if section.Link != c.want {
			t.Errorf("Read(%q, %q).Link = %q, want %q", c.guide, c.heading, section.Link, c.want)
		}
	}
}

func TestRead(t *testing.T) {
	index := loadTestGuides(t)

	section, ok := index.Read("faq", "Pass value step")
	if !ok || section.Text != "How to pass a value through a step." {
		t.Fatalf("known heading read %+v, want its text", section)
	}
	if _, ok := index.Read("faq", "No such heading"); ok {
		t.Fatal("an unknown heading should not be found")
	}
}

func TestEmptyContent(t *testing.T) {
	index, err := Load(fstest.MapFS{})
	if err != nil {
		t.Fatalf("Load of an empty folder: %v", err)
	}
	if hits := index.Search("value", 5); len(hits) != 0 {
		t.Fatalf("empty index returned %d hits", len(hits))
	}
}
