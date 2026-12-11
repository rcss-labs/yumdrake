// Package docs holds the Yumdrake guides compiled into the assistant and searches them by keyword.
package docs

import (
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/rcss-labs/yumdrake/assistant/internal/tools"
)

const (
	snippetChars   = 240
	readChars      = 6000
	headingWeight  = 3
	howToFolder    = "how-to"
	referenceGuide = "yaml-reference"
	referenceLink  = "/reference"
)

var _ tools.DocSearcher = (*Index)(nil)

var stopWords = map[string]bool{
	"the": true, "a": true, "an": true, "to": true, "of": true, "in": true, "on": true, "how": true,
	"do": true, "i": true, "is": true, "for": true, "and": true, "my": true,
}

var (
	headingLine = regexp.MustCompile(`^(#{1,4})\s+(.+?)\s*#*\s*$`)
	fenceOpen   = regexp.MustCompile("^```\\s*(\\S*)\\s*$")
	fenceClose  = regexp.MustCompile("^```\\s*$")
	quoteMark   = regexp.MustCompile(`^>\s?`)
	inlineCode  = regexp.MustCompile("`([^`]*)`")
	boldText    = regexp.MustCompile(`\*\*(.+?)\*\*`)
	linkText    = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
)

// Index is the set of sections of every loaded guide, in guide then document order.
type Index struct {
	sections []section
}

type section struct {
	guide     string
	heading   string
	headingID string
	text      string
	link      string
}

// Load reads every .md file under fsys and splits it into sections at ## and ### headings.
func Load(fsys fs.FS) (*Index, error) {
	var sections []section
	err := fs.WalkDir(fsys, ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || path.Ext(name) != ".md" {
			return nil
		}
		body, readErr := fs.ReadFile(fsys, name)
		if readErr != nil {
			return readErr
		}
		guide := strings.TrimSuffix(path.Base(name), ".md")
		sections = append(sections, splitGuide(guide, path.Dir(name), string(body))...)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("load docs: %w", err)
	}
	return &Index{sections: sections}, nil
}

// Search ranks the sections that hold a query term; a heading match weighs headingWeight times a body match.
func (index *Index) Search(query string, limit int) []tools.DocHit {
	terms := searchTerms(query)
	if len(terms) == 0 || limit <= 0 {
		return nil
	}
	type candidate struct {
		position int
		score    int
	}
	var candidates []candidate
	for position, current := range index.sections {
		if score := scoreSection(current, terms); score > 0 {
			candidates = append(candidates, candidate{position: position, score: score})
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		left, right := index.sections[candidates[i].position], index.sections[candidates[j].position]
		if candidates[i].score != candidates[j].score {
			return candidates[i].score > candidates[j].score
		}
		if left.guide != right.guide {
			return left.guide < right.guide
		}
		return candidates[i].position < candidates[j].position
	})
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	hits := make([]tools.DocHit, 0, len(candidates))
	for _, found := range candidates {
		current := index.sections[found.position]
		hits = append(hits, tools.DocHit{
			Guide:     current.guide,
			Heading:   current.heading,
			HeadingID: current.headingID,
			Snippet:   tools.Clip(current.text, snippetChars),
			Link:      current.link,
			Score:     found.score,
		})
	}
	return hits
}

// Read returns the section of guide whose heading text or heading id is heading.
func (index *Index) Read(guide, heading string) (tools.DocSection, bool) {
	for _, current := range index.sections {
		if current.guide == guide && (current.heading == heading || current.headingID == heading) {
			return tools.DocSection{
				Guide:     current.guide,
				Heading:   current.heading,
				HeadingID: current.headingID,
				Text:      tools.Clip(current.text, readChars),
				Link:      current.link,
			}, true
		}
	}
	return tools.DocSection{}, false
}

type headingSpan struct {
	level     int
	text      string
	id        string
	lineIndex int
}

// splitGuide cuts one guide into sections. Text before the first ## or ### heading is the section named after the
// file's # title (or the guide name when there is no title). Heading ids count every heading, as the web does.
func splitGuide(guide, dir, body string) []section {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	headings := collectHeadings(lines)

	var sections []section
	title, titleID := "", ""
	titleLine := -1
	for _, found := range headings {
		if found.level == 1 {
			title, titleID, titleLine = found.text, found.id, found.lineIndex
			break
		}
	}
	firstSplit := len(lines)
	for _, found := range headings {
		if found.level == 2 || found.level == 3 {
			firstSplit = found.lineIndex
			break
		}
	}
	preface := joinBody(lines, 0, firstSplit, titleLine)
	if title != "" || preface != "" {
		sections = append(sections, newSection(guide, dir, prefaceHeading(title, guide), prefaceID(titleID, guide), preface))
	}

	for position, found := range headings {
		if found.level != 2 && found.level != 3 {
			continue
		}
		end := len(lines)
		for _, next := range headings[position+1:] {
			if next.level == 2 || next.level == 3 {
				end = next.lineIndex
				break
			}
		}
		sections = append(sections, newSection(guide, dir, found.text, found.id, joinBody(lines, found.lineIndex+1, end, -1)))
	}
	return sections
}

func prefaceHeading(title, guide string) string {
	if title == "" {
		return guide
	}
	return title
}

func prefaceID(titleID, guide string) string {
	if titleID != "" {
		return titleID
	}
	return slugify(guide)
}

func newSection(guide, dir, heading, id, text string) section {
	link := ""
	switch {
	case dir == howToFolder:
		link = "/" + howToFolder + "/" + guide + "#" + id
	case guide == referenceGuide:
		link = referenceLink
	}
	return section{guide: guide, heading: heading, headingID: id, text: text, link: link}
}

// collectHeadings finds every heading outside fenced code, reading through quote markers as the web does.
func collectHeadings(lines []string) []headingSpan {
	var headings []headingSpan
	slugCounts := map[string]int{}
	inFence := false
	for index, raw := range lines {
		line := raw
		for quoteMark.MatchString(line) {
			line = quoteMark.ReplaceAllString(line, "")
		}
		if inFence {
			if fenceClose.MatchString(line) {
				inFence = false
			}
			continue
		}
		if fenceOpen.MatchString(line) {
			inFence = true
			continue
		}
		match := headingLine.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		text := plainText(match[2])
		base := slugify(text)
		seen := slugCounts[base]
		slugCounts[base] = seen + 1
		id := base
		if seen > 0 {
			id = fmt.Sprintf("%s-%d", base, seen)
		}
		headings = append(headings, headingSpan{level: len(match[1]), text: text, id: id, lineIndex: index})
	}
	return headings
}

// joinBody returns the trimmed text of lines [from, to), leaving out the line at skip (-1 for none).
func joinBody(lines []string, from, to, skip int) string {
	var kept []string
	for index := from; index < to && index < len(lines); index++ {
		if index == skip {
			continue
		}
		kept = append(kept, lines[index])
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

func plainText(source string) string {
	text := inlineCode.ReplaceAllString(source, "$1")
	text = boldText.ReplaceAllString(text, "$1")
	return linkText.ReplaceAllString(text, "$1")
}

// slugify gives a heading the id the web's Markdown renderer gives it.
func slugify(text string) string {
	var kept strings.Builder
	for _, char := range strings.ToLower(text) {
		if unicode.IsLetter(char) || unicode.IsNumber(char) || unicode.IsSpace(char) || char == '_' || char == '-' {
			kept.WriteRune(char)
		}
	}
	return strings.Join(strings.FieldsFunc(strings.TrimSpace(kept.String()), unicode.IsSpace), "-")
}

func tokenize(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(char rune) bool {
		return !unicode.IsLetter(char) && !unicode.IsNumber(char)
	})
}

func searchTerms(query string) []string {
	var terms []string
	for _, term := range tokenize(query) {
		if !stopWords[term] {
			terms = append(terms, term)
		}
	}
	return terms
}

func scoreSection(current section, terms []string) int {
	headingCounts := countWords(current.heading)
	bodyCounts := countWords(current.text)
	score := 0
	for _, term := range terms {
		score += headingWeight*headingCounts[term] + bodyCounts[term]
	}
	return score
}

func countWords(text string) map[string]int {
	counts := map[string]int{}
	for _, word := range tokenize(text) {
		counts[word]++
	}
	return counts
}
