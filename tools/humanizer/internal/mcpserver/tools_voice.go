package mcpserver

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mad01/thismoon/tools/humanizer/internal/voice"
)

type voiceProfileInput struct {
	Text     string `json:"text"               jsonschema:"text sample to profile; 500+ words gives the most reliable metrics"`
	Markdown bool   `json:"markdown,omitempty" jsonschema:"read the text as markdown: leave frontmatter, code blocks, headings, lists, tables, images and quotes out of the prose, and return their counts in layout"`
}

type voiceDiffInput struct {
	Draft    string `json:"draft"              jsonschema:"the AI-generated or AI-edited draft"`
	Sample   string `json:"sample"             jsonschema:"a reference sample of the target voice (e.g. the user's own prior writing)"`
	Markdown bool   `json:"markdown,omitempty" jsonschema:"read the draft and the sample as markdown and add their layout counts to the diff"`
}

type voiceDiffOutput struct {
	DraftProfile  voice.Profile `json:"draft_profile"`
	SampleProfile voice.Profile `json:"sample_profile"`
	Diff          voice.Diff    `json:"diff"`
}

func registerVoiceTools(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "humanizer_voice_profile",
		Description: "Compute a quantitative voice profile: sentence-length distribution (mean/stddev/p50/p90), punctuation density (em-dash, semicolon, colon, paren, comma per 100 words), contraction rate, hyphenated-pair density, bold density, type-token ratio, Flesch reading ease, and top bigrams/trigrams. " +
			"Use on a user's writing sample to capture their voice, or on an AI draft to diagnose tells like low contraction rate or uniform sentence length. " +
			"With markdown set, the metrics cover the prose only, and layout counts headings (level 2 and deeper), question headings, list lines and table rows, with rates per 1000 prose words.",
		Annotations: &mcp.ToolAnnotations{
			OpenWorldHint: new(false),
			ReadOnlyHint:  true,
		},
	}, handleVoiceProfile)

	mcp.AddTool(s, &mcp.Tool{
		Name: "humanizer_voice_diff",
		Description: "Profile a draft and a sample, then return a metric-by-metric delta sorted by magnitude. " +
			"Use when the user provides their own writing as a voice reference: the diff shows which metrics to match during rewrite (e.g. \"sample is shorter, sample uses contractions 3x more, draft has too many em-dashes\"). " +
			"With markdown set, both texts are read as markdown and the layout counts join the diff, so a draft's layout can be compared to a reference text.",
		Annotations: &mcp.ToolAnnotations{
			OpenWorldHint: new(false),
			ReadOnlyHint:  true,
		},
	}, handleVoiceDiff)
}

func handleVoiceProfile(
	_ context.Context,
	_ *mcp.CallToolRequest,
	in voiceProfileInput,
) (*mcp.CallToolResult, voice.Profile, error) {
	if strings.TrimSpace(in.Text) == "" {
		return nil, voice.Profile{}, fmt.Errorf("humanizer_voice_profile: text is required")
	}
	return nil, computeProfile(in.Text, in.Markdown), nil
}

// computeProfile profiles text as markdown when the caller asked for it.
func computeProfile(text string, markdown bool) voice.Profile {
	if markdown {
		return voice.ComputeMarkdown(text)
	}
	return voice.Compute(text)
}

func handleVoiceDiff(
	_ context.Context,
	_ *mcp.CallToolRequest,
	in voiceDiffInput,
) (*mcp.CallToolResult, voiceDiffOutput, error) {
	if strings.TrimSpace(in.Draft) == "" {
		return nil, voiceDiffOutput{}, fmt.Errorf("humanizer_voice_diff: draft is required")
	}
	if strings.TrimSpace(in.Sample) == "" {
		return nil, voiceDiffOutput{}, fmt.Errorf("humanizer_voice_diff: sample is required")
	}
	draft := computeProfile(in.Draft, in.Markdown)
	sample := computeProfile(in.Sample, in.Markdown)
	return nil, voiceDiffOutput{
		DraftProfile:  draft,
		SampleProfile: sample,
		Diff:          voice.DiffProfiles(draft, sample),
	}, nil
}
