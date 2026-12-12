package digest

import (
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const testPublicURL = "https://yd.example"

func testFacts() Facts {
	return Facts{
		Channel: "#deploys",
		From:    time.Date(2026, time.December, 5, 0, 0, 0, 0, time.UTC),
		To:      time.Date(2026, time.December, 12, 0, 0, 0, 0, time.UTC),
	}
}

func TestTemplateListsEachSection(t *testing.T) {
	f := testFacts()
	f.Shipped = []RunFact{{RunID: 42, Job: "Api", Environment: "prod", Versions: "Backend 2.31.0 (4)", State: "succeeded"}}
	f.Failed = []RunFact{{RunID: 43, Job: "Web", Environment: "prod", State: "failed", Reason: "deploy web: health check timed out"}}
	f.Restores = []RunFact{{RunID: 44, Job: "Api", Environment: "prod", State: "partially_succeeded"}}
	f.SlowSteps = []StepFact{{Use: "deploy api", Service: "api", Attempts: 5, P90: 4*time.Minute + 5*time.Second}}
	f.FlakySteps = []StepFact{{Use: "migrate", Attempts: 10, FailedAttempts: 3, PassedOnRetry: 2, TimeLost: 90 * time.Second}}
	f.Drift = []DriftFact{{RunID: 45, Job: "Api", Environment: "staging", Service: "db"}}

	want := "*Weekly digest for #deploys*, 5 Dec to 12 Dec\n\n" +
		"*Shipped* (1)\n" +
		"• <https://yd.example/runs/42|run 42> Api to prod: Backend 2.31.0 (4)\n\n" +
		"*Failed* (1)\n" +
		"• <https://yd.example/runs/43|run 43> Web in prod: deploy web: health check timed out\n\n" +
		"*Restores* (1)\n" +
		"• <https://yd.example/runs/44|run 44> Api in prod, partially succeeded\n\n" +
		"*Slow steps*\n" +
		"• deploy api (api): p90 4m05s, 5 attempts\n\n" +
		"*Flaky steps*\n" +
		"• migrate: passed on retry 2 times, 3 of 10 attempts failed, 1m30s lost\n\n" +
		"*Drift*\n" +
		"• <https://yd.example/runs/45|run 45> Api in staging: db changed since planning"

	if got := Template(f, testPublicURL, time.UTC); got != want {
		t.Errorf("Template() =\n%s\n\nwant\n%s", got, want)
	}
}

func TestTemplateSaysNothingRanWhenEmpty(t *testing.T) {
	want := "*Weekly digest for #deploys*, 5 Dec to 12 Dec\n\nNothing ran for this team this week."
	if got := Template(testFacts(), testPublicURL, time.UTC); got != want {
		t.Errorf("Template() = %q, want %q", got, want)
	}
}

func TestTemplateCutsLongListsAtMaxItems(t *testing.T) {
	f := testFacts()
	for i := 0; i < 12; i++ {
		f.Shipped = append(f.Shipped, RunFact{RunID: int64(100 - i), Job: "Api", Environment: "prod"})
	}
	got := Template(f, testPublicURL, time.UTC)
	if n := strings.Count(got, "• "); n != MaxItems {
		t.Errorf("listed %d shipped lines, want %d", n, MaxItems)
	}
	if !strings.Contains(got, "\nand 2 more") {
		t.Errorf("Template() does not say \"and 2 more\":\n%s", got)
	}
}

func TestTemplateEscapesValues(t *testing.T) {
	f := testFacts()
	f.Shipped = []RunFact{{RunID: 42, Job: "<!channel> & co", Environment: "prod"}}
	got := Template(f, testPublicURL, time.UTC)
	if !strings.Contains(got, "&lt;!channel&gt; &amp; co to prod") {
		t.Errorf("Template() did not escape the job name:\n%s", got)
	}
}

func TestTemplateCutsAtMaxTextRunes(t *testing.T) {
	f := testFacts()
	longJob := strings.Repeat("é", 300)
	for i := 0; i < MaxItems; i++ {
		f.Shipped = append(f.Shipped, RunFact{RunID: int64(i), Job: longJob, Environment: "prod"})
		f.Failed = append(f.Failed, RunFact{RunID: int64(100 + i), Job: longJob, Environment: "prod", Reason: longJob})
	}
	got := Template(f, testPublicURL, time.UTC)
	if !utf8.ValidString(got) {
		t.Fatal("Template() cut a multi-byte character in half")
	}
	if n := utf8.RuneCountInString(got); n > MaxTextRunes {
		t.Errorf("Template() has %d runes, want at most %d", n, MaxTextRunes)
	}
	if !strings.Contains(got, "\nand ") || !strings.HasSuffix(got, " more lines") {
		t.Errorf("a cut Template() does not end by counting the lines it dropped:\n%s", got[len(got)-80:])
	}
}

func TestTemplateCutsAtLineBoundaries(t *testing.T) {
	f := testFacts()
	// Each line holds an entity and a link, so a blind cut would split one.
	job := strings.Repeat("a&b ", 60)
	for i := 0; i < MaxItems; i++ {
		f.Shipped = append(f.Shipped, RunFact{RunID: int64(1000 + i), Job: job, Environment: "prod"})
		f.Failed = append(f.Failed, RunFact{RunID: int64(2000 + i), Job: job, Environment: "prod", Reason: job})
	}
	got := Template(f, testPublicURL, time.UTC)
	assertWholeMarkup(t, got)
	if n := utf8.RuneCountInString(got); n > MaxTextRunes {
		t.Errorf("Template() has %d runes, want at most %d", n, MaxTextRunes)
	}
	lines := strings.Split(got, "\n")
	last := lines[len(lines)-1]
	if !strings.HasPrefix(last, "and ") || !strings.HasSuffix(last, " more lines") {
		t.Errorf("last line = %q, want a count of the lines left out", last)
	}
}

// assertWholeMarkup fails when text ends inside an entity or a Slack link.
func assertWholeMarkup(t *testing.T, text string) {
	t.Helper()
	if strings.Count(text, "<") != strings.Count(text, ">") {
		t.Errorf("text splits a link: %d '<' and %d '>'", strings.Count(text, "<"), strings.Count(text, ">"))
	}
	for _, line := range strings.Split(text, "\n") {
		if i := strings.LastIndex(line, "&"); i >= 0 && !strings.Contains(line[i:], ";") {
			t.Errorf("line splits an entity: %q", line)
		}
	}
}

func TestShortDuration(t *testing.T) {
	cases := []struct {
		in   time.Duration
		want string
	}{
		{45 * time.Second, "45s"},
		{4 * time.Minute, "4m"},
		{4*time.Minute + 5*time.Second, "4m05s"},
		{time.Hour, "1h"},
		{time.Hour + 5*time.Minute, "1h05m"},
		{59600 * time.Millisecond, "1m"},
	}
	for _, c := range cases {
		if got := shortDuration(c.in); got != c.want {
			t.Errorf("shortDuration(%s) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestFactsTextNamesRunsWithoutLinks(t *testing.T) {
	f := testFacts()
	f.Shipped = []RunFact{{RunID: 42, Job: "Api", Environment: "prod", Label: "v2", Versions: "Backend 2.31.0 (4)"}}
	got := FactsText(f)
	if !strings.Contains(got, "run 42") {
		t.Errorf("FactsText() does not name run 42:\n%s", got)
	}
	if strings.Contains(got, "<") {
		t.Errorf("FactsText() has Slack markup:\n%s", got)
	}
	if !strings.Contains(got, "Drift: none") {
		t.Errorf("FactsText() does not say there is no drift:\n%s", got)
	}
}

func TestFinishLinksOnlyKnownRuns(t *testing.T) {
	f := testFacts()
	f.Shipped = []RunFact{{RunID: 42}}
	f.Failed = []RunFact{{RunID: 43}}
	got := Finish("run 42 shipped, Run #43 failed, run 999 is unknown.", f, testPublicURL, time.UTC)
	for _, want := range []string{"<https://yd.example/runs/42|run 42>", "<https://yd.example/runs/43|Run #43>", "run 999 is unknown"} {
		if !strings.Contains(got, want) {
			t.Errorf("Finish() does not contain %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "runs/999") {
		t.Errorf("Finish() linked the unknown run 999:\n%s", got)
	}
}

func TestFinishEscapesTheAnswer(t *testing.T) {
	got := Finish("<!here> ping the team", testFacts(), testPublicURL, time.UTC)
	if !strings.Contains(got, "&lt;!here&gt; ping the team") {
		t.Errorf("Finish() did not escape the answer:\n%s", got)
	}
	if strings.Contains(got, "<!") {
		t.Errorf("Finish() left Slack markup in the answer:\n%s", got)
	}
}

func TestFinishAddsHeaderAndFooter(t *testing.T) {
	f := testFacts()
	want := Header(f, time.UTC) + "\n\nAll quiet.\n\n_Written by the assistant from Yumdrake's run records._"
	if got := Finish("All quiet.", f, testPublicURL, time.UTC); got != want {
		t.Errorf("Finish() = %q, want %q", got, want)
	}
}

func TestFinishKeepsTheFooterForALongAnswer(t *testing.T) {
	f := testFacts()
	f.Shipped = []RunFact{{RunID: 42}}
	var answer []string
	for i := 0; i < 400; i++ {
		answer = append(answer, "run 42 & the rest of line "+strings.Repeat("x", 30))
	}
	got := Finish(strings.Join(answer, "\n"), f, testPublicURL, time.UTC)
	if !strings.HasPrefix(got, Header(f, time.UTC)) {
		t.Errorf("Finish() lost the header: %q", got[:80])
	}
	if !strings.HasSuffix(got, footer) {
		t.Errorf("Finish() lost the footer: %q", got[len(got)-80:])
	}
	if n := utf8.RuneCountInString(got); n > MaxTextRunes {
		t.Errorf("Finish() has %d runes, want at most %d", n, MaxTextRunes)
	}
	assertWholeMarkup(t, got)
	if !strings.Contains(got, " more lines") {
		t.Errorf("Finish() does not say lines were left out")
	}
}

func TestFinishCutsOneHugeLineWithoutSplittingMarkup(t *testing.T) {
	f := testFacts()
	f.Shipped = []RunFact{{RunID: 42}}
	got := Finish(strings.Repeat("run 42 & ", 1000), f, testPublicURL, time.UTC)
	if !strings.HasSuffix(got, footer) || utf8.RuneCountInString(got) > MaxTextRunes {
		t.Errorf("Finish() = %d runes, footer kept: %v", utf8.RuneCountInString(got), strings.HasSuffix(got, footer))
	}
	assertWholeMarkup(t, got)
}

func TestLabelsAreDistinctAndSorted(t *testing.T) {
	if got := testFacts().Labels(); got != nil {
		t.Errorf("Labels() of an empty week = %#v, want nil", got)
	}
	f := testFacts()
	f.Shipped = []RunFact{{RunID: 1, Label: "prod"}, {RunID: 2, Label: "api"}}
	f.Failed = []RunFact{{RunID: 3, Label: "prod"}, {RunID: 4}}
	f.Drift = []DriftFact{{RunID: 5, Label: "web"}}
	f.StepLabels = []string{"staging", "api"}
	want := []string{"", "api", "prod", "staging", "web"}
	if got := f.Labels(); !reflect.DeepEqual(got, want) {
		t.Errorf("Labels() = %#v, want %#v", got, want)
	}
}
