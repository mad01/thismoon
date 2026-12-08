package voice

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The layout fixtures are two real blog posts: one with frontmatter, level
// 2 headings, list lines and tables, and one of plain paragraphs.
const (
	structuredPost = "../../testdata/layout/osv-scanner-vs-deps.md"
	plainPost      = "../../testdata/layout/backup-s3-arq.md"
)

func readFixture(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	return string(data)
}

// TestComputeMarkdownFixtures pins the layout counts of both posts, counted
// by hand in the files. The word counts get a range, since they follow the
// tokenizer rather than the layout.
func TestComputeMarkdownFixtures(t *testing.T) {
	tests := []struct {
		path               string
		minWords, maxWords int
		want               Layout
	}{
		{
			path: structuredPost, minWords: 900, maxWords: 1050,
			want: Layout{HeadingCount: 7, ListLineCount: 23, TableRowCount: 21},
		},
		{path: plainPost, minWords: 850, maxWords: 1000},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			p := ComputeMarkdown(readFixture(t, tt.path))
			if p.WordCount < tt.minWords || p.WordCount > tt.maxWords {
				t.Errorf("word count %d, want %d to %d", p.WordCount, tt.minWords, tt.maxWords)
			}
			if p.Layout == nil {
				t.Fatal("layout is nil")
			}
			tt.want.HeadingsPer1000Words = float64(
				tt.want.HeadingCount,
			) * 1000 / float64(
				p.WordCount,
			)
			tt.want.ListLinesPer1000Words = float64(
				tt.want.ListLineCount,
			) * 1000 / float64(
				p.WordCount,
			)
			if *p.Layout != tt.want {
				t.Errorf("layout %+v, want %+v", *p.Layout, tt.want)
			}
		})
	}
}

// TestComputeWithoutMarkdownHasNoLayout keeps the plain profile's JSON as it
// was: no layout key at all.
func TestComputeWithoutMarkdownHasNoLayout(t *testing.T) {
	p := Compute(readFixture(t, structuredPost))
	if p.Layout != nil {
		t.Fatalf("plain profile has a layout: %+v", *p.Layout)
	}
	out, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), `"layout"`) {
		t.Errorf("plain profile JSON has a layout key: %s", out)
	}
}

func TestComputeMarkdownSkipsCodeFences(t *testing.T) {
	text := "Intro text here.\n\n```bash\n# not a heading\n## not one either\n- not a list\n| not a row\n```\n\n" +
		"~~~\n## still code\n~~~\n\n## A real heading?\n\nBody text here."
	p := ComputeMarkdown(text)
	want := Layout{HeadingCount: 1, QuestionHeadingCount: 1}
	want.HeadingsPer1000Words = 1000.0 / float64(p.WordCount)
	if *p.Layout != want {
		t.Errorf("layout %+v, want %+v", *p.Layout, want)
	}
	if p.WordCount != 6 {
		t.Errorf("word count %d, want 6 (code words left out)", p.WordCount)
	}
}

func TestComputeMarkdownSkipsFrontmatter(t *testing.T) {
	t.Run("closed block is left out", func(t *testing.T) {
		p := ComputeMarkdown("---\ntitle: alpha beta gamma\ntags: delta\n---\nOne two three.")
		if p.WordCount != 3 {
			t.Errorf("word count %d, want 3", p.WordCount)
		}
	})
	t.Run("unclosed block stays prose", func(t *testing.T) {
		p := ComputeMarkdown("---\nOne two three.")
		if p.WordCount != 3 {
			t.Errorf("word count %d, want 3", p.WordCount)
		}
	})
	t.Run("block not at the top stays prose", func(t *testing.T) {
		p := ComputeMarkdown("One two.\n---\nthree four\n---\n")
		if p.WordCount != 4 {
			t.Errorf("word count %d, want 4", p.WordCount)
		}
	})
}

func TestComputeMarkdownLineKinds(t *testing.T) {
	text := "# Title words\n\n## Why this?\n### How ###\n#hashtag stays prose\n\n" +
		"- one\n* two\n+ three\n  - nested\n1. first\n12. twelfth\n-not a list\n\n" +
		"| a | b |\n|---|---|\n\n![alt words](img.png)\n\n> quoted words\n\nProse line."
	p := ComputeMarkdown(text)
	want := Layout{HeadingCount: 2, QuestionHeadingCount: 1, ListLineCount: 6, TableRowCount: 2}
	want.HeadingsPer1000Words = 2000.0 / float64(p.WordCount)
	want.ListLinesPer1000Words = 6000.0 / float64(p.WordCount)
	if *p.Layout != want {
		t.Errorf("layout %+v, want %+v", *p.Layout, want)
	}
	// Left in the prose: "#hashtag stays prose", "-not a list", "Prose line."
	if p.WordCount != 8 {
		t.Errorf("word count %d, want 8", p.WordCount)
	}
}

func TestComputeMarkdownZeroProseWords(t *testing.T) {
	p := ComputeMarkdown("## Only a heading\n\n- and a list line\n")
	want := Layout{HeadingCount: 1, ListLineCount: 1}
	if p.WordCount != 0 || p.Layout == nil || *p.Layout != want {
		t.Errorf("got words=%d layout=%+v, want 0 words and %+v", p.WordCount, p.Layout, want)
	}
}

var layoutMetrics = []string{
	"heading_count",
	"headings_per_1000_words",
	"question_heading_count",
	"list_line_count",
	"list_lines_per_1000_words",
	"table_row_count",
}

func TestDiffLayoutNeedsBothSides(t *testing.T) {
	structured := ComputeMarkdown(readFixture(t, structuredPost))
	plain := ComputeMarkdown(readFixture(t, plainPost))

	t.Run("both sides have a layout", func(t *testing.T) {
		got := metricsByName(DiffProfiles(structured, plain))
		for _, name := range layoutMetrics {
			if _, ok := got[name]; !ok {
				t.Errorf("diff lacks %s", name)
			}
		}
		if m := got["table_row_count"]; m.Draft != 21 || m.Sample != 0 {
			t.Errorf("table_row_count delta %+v, want draft 21 and sample 0", m)
		}
	})

	t.Run("one side has none", func(t *testing.T) {
		want := DiffProfiles(withoutLayout(structured), withoutLayout(plain))
		for name := range metricsByName(want) {
			if slices.Contains(layoutMetrics, name) {
				t.Errorf("diff without layouts has %s", name)
			}
		}
		for _, got := range []Diff{
			DiffProfiles(structured, withoutLayout(plain)),
			DiffProfiles(withoutLayout(structured), plain),
		} {
			if !reflect.DeepEqual(got, want) {
				t.Errorf("one-sided diff differs from the diff without layouts:\n%+v", got)
			}
		}
	})
}

func withoutLayout(p Profile) Profile {
	p.Layout = nil
	return p
}

func metricsByName(d Diff) map[string]MetricDelta {
	out := make(map[string]MetricDelta, len(d.Metrics))
	for _, m := range d.Metrics {
		out[m.Metric] = m
	}
	return out
}
