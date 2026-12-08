package cli

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/tools/humanizer/internal/voice"
)

var (
	profileJSON        bool
	profileDiffAgainst string
	profileMarkdown    bool
)

var profileCmd = &cobra.Command{
	Use:   "profile [file]",
	Short: "Compute a quantitative voice profile (sentence stats, punctuation density, vocabulary)",
	Long: `Compute metrics about a writing sample: sentence length distribution,
punctuation density, contraction rate, hyphenated-pair rate, type-token ratio,
Flesch reading ease, and top bigrams/trigrams.

With --diff=<sample-file>, also prints a metric-by-metric delta between
the input and the sample: useful for matching a user's voice.

With --markdown, the input and the --diff sample are read as markdown.
Frontmatter, code blocks, headings, lists, tables, images and quotes are
left out of the prose, and a layout line counts the headings, list lines
and table rows, so a draft's layout can be compared to a reference text.`,
	Args: cobra.MaximumNArgs(1),
	RunE: runProfile,
}

func init() {
	profileCmd.Flags().BoolVar(&profileJSON, "json", false, "emit the profile as JSON")
	profileCmd.Flags().
		StringVar(&profileDiffAgainst, "diff", "", "path to a sample file; also print the delta")
	profileCmd.Flags().BoolVar(&profileMarkdown, "markdown", false,
		"read the input and the --diff sample as markdown and count their layout")
	rootCmd.AddCommand(profileCmd)
}

// computeProfile profiles text as markdown when --markdown is set.
func computeProfile(text string) voice.Profile {
	if profileMarkdown {
		return voice.ComputeMarkdown(text)
	}
	return voice.Compute(text)
}

func runProfile(cmd *cobra.Command, args []string) error {
	text, err := readInput(args)
	if err != nil {
		return err
	}
	p := computeProfile(text)

	if profileDiffAgainst == "" {
		if profileJSON {
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetIndent("", "  ")
			return enc.Encode(p)
		}
		printProfile(cmd.OutOrStdout(), "input", p)
		return nil
	}

	sampleText, err := readInput([]string{profileDiffAgainst})
	if err != nil {
		return err
	}
	sample := computeProfile(sampleText)
	diff := voice.DiffProfiles(p, sample)

	payload := struct {
		Draft  voice.Profile `json:"draft_profile"`
		Sample voice.Profile `json:"sample_profile"`
		Diff   voice.Diff    `json:"diff"`
	}{p, sample, diff}
	if profileJSON {
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetIndent("", "  ")
		return enc.Encode(payload)
	}
	out := cmd.OutOrStdout()
	printProfile(out, "draft", p)
	fmt.Fprintln(out)
	printProfile(out, "sample", sample)
	fmt.Fprintln(out)
	fmt.Fprintln(out, "Diff (draft - sample, sorted by magnitude):")
	for _, m := range diff.Metrics {
		fmt.Fprintf(out, "  %-40s  %+8.2f  (draft=%.2f  sample=%.2f)  %s\n",
			m.Metric, m.Delta, m.Draft, m.Sample, m.Direction)
	}
	return nil
}

func printProfile(w io.Writer, label string, p voice.Profile) {
	fmt.Fprintf(w, "Profile: %s\n", label)
	fmt.Fprintf(w, "  words=%d  sentences=%d  paragraphs=%d  unique=%d  TTR=%.3f\n",
		p.WordCount, p.SentenceCount, p.ParagraphCount, p.UniqueWords, p.TypeTokenRatio)
	fmt.Fprintf(w, "  sentence_length mean=%.1f stddev=%.1f p50=%d p90=%d\n",
		p.SentenceLengthMean, p.SentenceLengthStdDev, p.SentenceLengthP50, p.SentenceLengthP90)
	fmt.Fprintf(
		w,
		"  density/100w  em-dash=%.2f semicolon=%.2f colon=%.2f paren=%.2f comma=%.2f hyphenated-pair=%.2f bold=%.2f contractions=%.2f\n",
		p.EmDashDensity,
		p.SemicolonDensity,
		p.ColonDensity,
		p.ParenDensity,
		p.CommaDensity,
		p.HyphenatedDensity,
		p.BoldDensity,
		p.ContractionRate,
	)
	fmt.Fprintf(w, "  flesch=%.1f\n", p.FleschReadingEase)
	if p.Layout != nil {
		printLayout(w, *p.Layout)
	}
	if len(p.TopBigrams) > 0 {
		fmt.Fprintf(w, "  top-bigrams:")
		for _, g := range p.TopBigrams {
			fmt.Fprintf(w, " %q:%d", g.Text, g.Count)
		}
		fmt.Fprintln(w)
	}
	if len(p.TopTrigrams) > 0 {
		fmt.Fprintf(w, "  top-trigrams:")
		for _, g := range p.TopTrigrams {
			fmt.Fprintf(w, " %q:%d", g.Text, g.Count)
		}
		fmt.Fprintln(w)
	}
}

func printLayout(w io.Writer, l voice.Layout) {
	fmt.Fprintf(
		w,
		"  layout  headings=%d (%.2f/1000w) question-headings=%d list-lines=%d (%.2f/1000w) table-rows=%d\n",
		l.HeadingCount,
		l.HeadingsPer1000Words,
		l.QuestionHeadingCount,
		l.ListLineCount,
		l.ListLinesPer1000Words,
		l.TableRowCount,
	)
}
