// Package render compiles a page's structured JSON source into the HTML
// fragment stored on disk: RenderDoc turns a Doc into a briefing-block fragment,
// RenderGraph turns a GraphInput into the Cytoscape init script, and the upgrade
// path deterministically rewrites legacy raw-HTML pages. The server serves the
// rendered fragment; the browser assembles the full page client-side.
package render

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"html/template"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mad01/thismoon/services/present/internal/images"
	"github.com/mad01/thismoon/webkit"
)

// Doc is the structured input format for page content. The model passes this
// as JSON; the MCP layer calls RenderDoc to produce the HTML body fragment
// stored in content.html.
type Doc struct {
	Summary  string    `json:"summary,omitempty"`
	Meta     string    `json:"meta,omitempty"`
	Chips    []Chip    `json:"chips,omitempty"`
	Sections []Section `json:"sections"`

	// Deck chrome: the view's furniture around the slides, read by the deck
	// view only; the brief ignores every one of them, and RenderDoc emits
	// nothing for them. All optional; a Doc that sets none renders as it did
	// before they existed. In the deck rendition (RenderDeck) they travel to
	// the browser as one JSON script island at the head of the fragment,
	// emitted only when at least one is set, and the presenter becomes a
	// byline under the meta line.
	Logo         string `json:"logo,omitempty"`          // "" = the embedded repo logo, "none" hides it, an http(s) URL replaces it
	LogoPosition string `json:"logo_position,omitempty"` // bottom-right (default), bottom-left, top-left, top-right
	Progress     string `json:"progress,omitempty"`      // dots (default), bar, none
	Presenter    string `json:"presenter,omitempty"`     // byline under the meta line on the title slide and in the footer
	Footer       string `json:"footer,omitempty"`        // footer text; "" = the deck title, "none" suppresses the line

	// Transition is how the deck view moves between slides: fade (the
	// default), slide (a 24 px nudge in the direction of travel), or none (a
	// cut). It rides in the chrome island only when set and not fade, so a
	// deck without it keeps its stored bytes.
	Transition string `json:"transition,omitempty"`
}

// Deck chrome vocabularies, validated at compile time like a panel accent.
var (
	logoPositions = []string{"bottom-right", "bottom-left", "top-left", "top-right"}
	progressKinds = []string{"dots", "bar", "none"}
	transitions   = []string{"fade", "slide", "none"}
	layouts       = []string{"default", "center", "statement", "section", splitLayout}
	// chartKinds is the chart block's kind vocabulary. An empty kind draws
	// as bar, the client's default; any other name outside the list is
	// refused at compile time instead of drawing as a line chart.
	chartKinds = []string{
		"bar", "line", "area", "sparkline", "stacked-bar", "horizontal-bar", "doughnut", "scatter", "sankey", "ribbon",
	}
	// ribbonOrders is how a ribbon chart orders the categories inside a
	// column: by rank (value, largest on top; the default) or as given.
	ribbonOrders = []string{"rank", "given"}
	// diagramKinds is a diagram node's kind vocabulary: the shape the box
	// takes. An empty kind draws as service, the plain box.
	diagramKinds = []string{"service", "store", "queue", "person", "external"}
	// diagramDirections is how a diagram's layers run: LR left to right (the
	// default), TB top to bottom.
	diagramDirections = []string{"LR", "TB"}
)

// ribbonMaxSeries is the palette's series roles, series-1 to series-4. A
// fifth ribbon series would repeat the first colour, and ranks that reorder
// every column make two same-coloured bands unreadable. Like every cap
// below, it equals its entry in the limits table, which TestCapsMatchLimits
// checks.
const ribbonMaxSeries = 4

// Caps on a diagram: past them the picture is a hairball on a slide and the
// layout takes long enough to notice. The skill says to split the picture
// over slides instead.
const (
	diagramMaxNodes  = 24
	diagramMaxGroups = 12
	diagramMaxDepth  = 2 // a group inside a group inside the diagram
)

// DiagramKinds returns the node kinds a diagram may name, in the order the
// docs list them. The MCP schema text and the skill pin the same list.
func DiagramKinds() []string { return slices.Clone(diagramKinds) }

// DiagramDirections returns the directions a diagram may name.
func DiagramDirections() []string { return slices.Clone(diagramDirections) }

// ChartKinds returns the chart kinds a chart block may name, in the order
// the docs list them. The MCP schema text and the skill pin the same list.
func ChartKinds() []string { return slices.Clone(chartKinds) }

// chromeTransition is the transition value the island carries: empty for
// the default fade, which the deck view assumes when the island says
// nothing.
func (d Doc) chromeTransition() string {
	if d.Transition == "fade" {
		return ""
	}
	return d.Transition
}

// hasChrome reports whether any deck chrome field is set, which is when the
// renderer emits the chrome island.
func (d Doc) hasChrome() bool {
	return d.Logo != "" || d.LogoPosition != "" || d.Progress != "" || d.Presenter != "" ||
		d.Footer != "" || d.chromeTransition() != ""
}

// Chip is an inline tag rendered in a chip-row.
type Chip struct {
	Text  string `json:"text"`
	Style string `json:"style,omitempty"` // stat, a, b, c, outline; empty = plain
}

// Section is a content section with a heading and blocks.
type Section struct {
	Heading string `json:"h"`
	// Deprecated: accepted and ignored since MAD-377, which removed the section
	// id badge. The field stays so stored doc.json and deck.json and the MCP
	// callers that still send it keep parsing.
	ID     string  `json:"id,omitempty"`
	Blocks []Block `json:"blocks"`

	// Slide fields, all optional. The deck view reads Layout, Notes, and
	// Reveal and the brief ignores them; Tone is honoured by both. Unset
	// fields emit nothing, so a section without them renders as before.
	Layout string `json:"layout,omitempty"` // default, center, statement, section, split
	Tone   string `json:"tone,omitempty"`   // a palette role (webkit.Roles): colours the slide's accent, bands the brief's section
	Notes  string `json:"notes,omitempty"`  // speaker notes, inline markdown, shown in the deck's drawer
	Reveal bool   `json:"reveal,omitempty"` // list items and top-level blocks appear one per Next
}

// dataLayout is the data-layout attribute value: the layout when it is set
// and not the default.
func (s Section) dataLayout() string {
	if s.Layout == "default" {
		return ""
	}
	return s.Layout
}

// Block is a discriminated union on T.
type Block struct {
	T string `json:"t"` // p, h3, callout, table, kv, list, panel, progress, graph, chart, diagram, code, html, columns, stat, quote, details, image, terminal

	// t=p, t=callout, t=h3, t=code, t=html, t=quote
	Text string `json:"text,omitempty"`

	// t=code
	Lang string `json:"lang,omitempty"` // language badge + Prism grammar hint; empty = "text"

	// t=callout
	Severity string `json:"sev,omitempty"` // info, warn, ok, error

	// t=table. Cols shares its wire key with a columns block's Columns and
	// Rows shares its with a terminal block's TerminalRows; the custom
	// (un)marshal below tells them apart by T.
	Cols []string   `json:"cols,omitempty"`
	Rows [][]string `json:"rows,omitempty"`

	// t=columns: two or three columns of blocks, equal widths, one column on
	// a narrow screen. Wire key cols. A column may hold any block but
	// columns and details; the page's one graph may sit in a column.
	Columns [][]Block `json:"-"`

	// t=terminal: a live terminal the browser attaches to the terminal
	// session present serve owns under this page and Session, so every
	// block naming the same session shows the same process. Cmd runs in
	// place of a plain login shell, Cwd is where it starts (empty = serve's
	// default), Prefill is one line typed into the session's input right
	// after it starts, with no newline, so it waits for Enter, and
	// TerminalRows is the height in rows (wire key rows, TerminalMinRows to
	// TerminalMaxRows; 0 = the browser's default).
	Session      string `json:"session,omitempty"`
	Cmd          string `json:"cmd,omitempty"`
	Cwd          string `json:"cwd,omitempty"`
	Prefill      string `json:"prefill,omitempty"`
	TerminalRows int    `json:"-"`

	// t=stat: a large figure (Value, shown verbatim) over a Label, with an
	// optional Subtitle line.
	Value string `json:"value,omitempty"`

	// t=quote: Text is the quotation, Cite the attribution.
	Cite string `json:"cite,omitempty"`

	// t=details: a collapsible Summary line over Blocks, closed by default.
	// The body may hold any block but graph, terminal, columns, and details,
	// and no stepped chart or diagram.
	Summary string  `json:"summary,omitempty"`
	Blocks  []Block `json:"blocks,omitempty"`

	// t=image: Src is an http(s) URL or the served path of an image in the
	// local store (the MCP tools turn a file on this machine into one before
	// the Doc is compiled); Alt is required, since read-aloud reads it in
	// the image's place; Caption is optional prose under the image.
	Src     string `json:"src,omitempty"`
	Alt     string `json:"alt,omitempty"`
	Caption string `json:"caption,omitempty"`

	// t=kv
	KV []KVPair `json:"kv,omitempty"`

	// t=list
	Items   []string `json:"items,omitempty"`
	Ordered bool     `json:"ordered,omitempty"`

	// t=panel
	Title    string `json:"title,omitempty"`
	Subtitle string `json:"sub,omitempty"`
	Accent   string `json:"accent,omitempty"` // a palette role (webkit.Roles) or the alias terracotta

	// t=progress: Note follows the label under the bar ("Index: 12 of 20"),
	// emitted only when set, so a progress block without one renders as it
	// always did. The progress endpoint matches a block by Label alone.
	Percent float64 `json:"pct,omitempty"`
	Label   string  `json:"label,omitempty"`
	Note    string  `json:"note,omitempty"`

	// t=chart
	Kind   string        `json:"kind,omitempty"`   // one of ChartKinds; empty draws as bar
	Unit   string        `json:"unit,omitempty"`   // value-axis unit label, e.g. ms
	XUnit  string        `json:"xunit,omitempty"`  // x-axis unit label (scatter only)
	Series []ChartSeries `json:"series,omitempty"` // every kind except sankey
	Flows  []ChartFlow   `json:"flows,omitempty"`  // sankey only
	Order  string        `json:"order,omitempty"`  // ribbon only: rank (default) or given
	// Frame, on a chart, keeps the card around it: every chart sits straight
	// on the page or slide unless frame is true. On an image, false drops
	// the border around the picture. Absent means the default either way,
	// so a pointer tells false from unset.
	Frame *bool `json:"frame,omitempty"`

	// t=diagram: an architecture picture laid out in the browser (ELK) and
	// drawn as SVG (D3), many per page. Nodes are boxes with a name and a
	// short text, Groups are labelled boundaries around them (a group may
	// sit inside another), Edges are labelled arrows between nodes, and
	// Direction is LR (default) or TB. Key is a row of tone swatches with
	// what each tone means, under the diagram; Caption is the prose under
	// that.
	Direction string           `json:"direction,omitempty"`
	Groups    []DiagramGroup   `json:"groups,omitempty"`
	Nodes     []DiagramNode    `json:"nodes,omitempty"`
	Edges     []DiagramEdge    `json:"edges,omitempty"`
	Key       []DiagramKeyItem `json:"key,omitempty"`

	// Steps makes a chart or a diagram walk through its data on a deck
	// slide, one step per Next: each entry is the caption shown under the
	// block at that step. A chart series whose Step names one appears at
	// that step; a ribbon walks its periods instead, one step per period;
	// a diagram shows the nodes, groups, and edges whose Step is at or
	// below it and lights up the step's Focus ids. The brief shows the
	// finished block with the captions as a numbered list.
	Steps []Step `json:"steps,omitempty"`
}

// DiagramNode is one box in a diagram: Label is its name, Text the short
// line under it (technology, purpose), Kind its shape (one of DiagramKinds;
// empty draws as service), Tone a graph tone for the box's colour family,
// Group the id of the group it sits in, and Step the 1-based step it
// appears at on a deck slide (0 = from the start).
type DiagramNode struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Text  string `json:"text,omitempty"`
	Kind  string `json:"kind,omitempty"`
	Tone  string `json:"tone,omitempty"`
	Group string `json:"group,omitempty"`
	Step  int    `json:"step,omitempty"`
}

// DiagramGroup is a labelled boundary around nodes (and groups): Tone is
// a graph tone for its tint, Group the id of the group it sits in.
type DiagramGroup struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Tone  string `json:"tone,omitempty"`
	Group string `json:"group,omitempty"`
	Step  int    `json:"step,omitempty"`
}

// DiagramEdge is a labelled arrow from one node to another. Flow marks it
// as carrying traffic: the line is dashed, and dots move along it (in the
// brief and on a slide alike) at a speed set by Weight against the
// heaviest flow edge; Reduce Motion drops the dots and keeps the dash.
// Step is the step it appears at, never before both ends.
type DiagramEdge struct {
	From   string  `json:"from"`
	To     string  `json:"to"`
	Label  string  `json:"label,omitempty"`
	Flow   bool    `json:"flow,omitempty"`
	Weight float64 `json:"weight,omitempty"`
	Step   int     `json:"step,omitempty"`
}

// DiagramKeyItem is one entry of a diagram's key: a swatch drawn in the
// colours a box of Tone takes (a graph tone), and Label, what the tone
// means on this diagram, in plain text.
type DiagramKeyItem struct {
	Tone  string `json:"tone"`
	Label string `json:"label"`
}

// blockFields is Block without its methods, so the (un)marshalers below can
// hand the plain struct to encoding/json without recursing into themselves.
type blockFields Block

// UnmarshalJSON reads cols and rows by block type: a table's cols are its
// header strings and its rows its arrays of cells, a columns block's cols
// are its arrays of blocks, and a terminal block's rows is its height.
// Every other field decodes as the struct tags say.
func (b *Block) UnmarshalJSON(data []byte) error {
	var raw struct {
		blockFields
		Cols json.RawMessage `json:"cols"`
		Rows json.RawMessage `json:"rows"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*b = Block(raw.blockFields)
	if err := b.decodeCols(raw.Cols); err != nil {
		return err
	}
	return b.decodeRows(raw.Rows)
}

// absent reports whether a raw field was missing or null.
func absent(raw json.RawMessage) bool { return len(raw) == 0 || string(raw) == "null" }

// blockDecodeError is a block's own decode error, raised once its type is
// known and naming the block. A columns block decoding the blocks it holds
// passes one on as it is, so the inner block's message leads.
type blockDecodeError struct{ err error }

func (e *blockDecodeError) Error() string { return e.err.Error() }
func (e *blockDecodeError) Unwrap() error { return e.err }

func blockDecodeErrorf(format string, args ...any) error {
	return &blockDecodeError{fmt.Errorf(format, args...)}
}

// decodeCols reads cols as a columns block's arrays of blocks or as any
// other block's header strings.
func (b *Block) decodeCols(raw json.RawMessage) error {
	if absent(raw) {
		return nil
	}
	if b.T == "columns" {
		if err := json.Unmarshal(raw, &b.Columns); err != nil {
			if inner, ok := errors.AsType[*blockDecodeError](err); ok {
				return inner
			}
			return blockDecodeErrorf("columns block: cols must be arrays of blocks: %w", err)
		}
		return nil
	}
	if err := json.Unmarshal(raw, &b.Cols); err != nil {
		return blockDecodeErrorf("%s block: cols must be strings: %w", b.T, err)
	}
	return nil
}

// decodeRows reads rows as a terminal block's height or as any other
// block's arrays of cells. A terminal's session is decoded by then, so its
// error names the session.
func (b *Block) decodeRows(raw json.RawMessage) error {
	if absent(raw) {
		return nil
	}
	if b.T == "terminal" {
		if err := json.Unmarshal(raw, &b.TerminalRows); err != nil {
			return blockDecodeErrorf("terminal %q: rows must be a whole number: %w", b.Session, err)
		}
		return nil
	}
	if err := json.Unmarshal(raw, &b.Rows); err != nil {
		return blockDecodeErrorf("%s block: rows must be arrays of strings: %w", b.T, err)
	}
	return nil
}

// MarshalJSON writes a columns block's Columns under cols and a terminal
// block's TerminalRows under rows; every other block marshals exactly as
// before, so the canonical JSON the store keeps for an existing page does
// not move.
func (b Block) MarshalJSON() ([]byte, error) {
	switch b.T {
	case "columns":
		return json.Marshal(struct {
			blockFields
			Cols [][]Block `json:"cols,omitempty"`
		}{blockFields(b), b.Columns})
	case "terminal":
		return json.Marshal(struct {
			blockFields
			Rows int `json:"rows,omitempty"`
		}{blockFields(b), b.TerminalRows})
	}
	return json.Marshal(blockFields(b))
}

// KVPair is a label-value pair within a kv block.
type KVPair struct {
	K string `json:"k"`
	V string `json:"v"`
}

// ChartSeries is one data series in a chart block.
type ChartSeries struct {
	Name   string       `json:"name,omitempty"`
	Color  string       `json:"color,omitempty"` // a series role (series-1 to series-4) or a legacy name; empty = auto by index
	Points []ChartPoint `json:"points"`
	Step   int          `json:"step,omitempty"` // 1-based step the series first shows at; 0 = from the start
}

// ChartPoint is one x/y datum. X is a category label (or the numeric x for a
// scatter chart, kept as its decimal string); Y the value.
type ChartPoint struct {
	X string  `json:"x,omitempty"`
	Y float64 `json:"y"`
}

// UnmarshalJSON accepts x as either a JSON string or a JSON number, so a
// scatter point can be written {"x": 12.5, "y": 3} without quoting. Numbers are
// stored as their shortest decimal form; the client parses them back.
func (p *ChartPoint) UnmarshalJSON(data []byte) error {
	var raw struct {
		X json.RawMessage `json:"x"`
		Y float64         `json:"y"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	p.Y = raw.Y
	p.X = ""
	if len(raw.X) == 0 || string(raw.X) == "null" {
		return nil
	}
	var s string
	if err := json.Unmarshal(raw.X, &s); err == nil {
		p.X = s
		return nil
	}
	var n float64
	if err := json.Unmarshal(raw.X, &n); err != nil {
		return fmt.Errorf("chart point x: want string or number, got %s", raw.X)
	}
	p.X = strconv.FormatFloat(n, 'f', -1, 64)
	return nil
}

// ChartFlow is one link in a sankey chart: Value units flow from From to To.
type ChartFlow struct {
	From  string  `json:"from"`
	To    string  `json:"to"`
	Value float64 `json:"value"`
}

// Step is one step of a stepped chart or diagram: the caption the deck
// shows under the block at that step and the brief lists under it. Focus,
// on a diagram, names the node and group ids that light up at that step
// while the rest dim; empty means nothing is singled out.
type Step struct {
	Caption string   `json:"caption"`
	Focus   []string `json:"focus,omitempty"`
}

// textNorms normalizes text for fixation reading and TTS pronunciation.
var textNorms = []struct {
	re   *regexp.Regexp
	repl string
}{
	// All-caps names pronounced as words.
	{regexp.MustCompile(`\bJIRA\b`), "jira"},

	// Unicode symbols to spoken words.
	{regexp.MustCompile(`→`), "to"},
	{regexp.MustCompile(`←`), "from"},
	{regexp.MustCompile(`↔`), "between"},
	{regexp.MustCompile(`×`), "times"},
	{regexp.MustCompile(`÷`), "divided by"},
	{regexp.MustCompile(`≈`), "approximately"},
	{regexp.MustCompile(`≠`), "not equal to"},
	{regexp.MustCompile(`≤`), "at most"},
	{regexp.MustCompile(`≥`), "at least"},
	{regexp.MustCompile(`[✓✔]`), "yes"},
	{regexp.MustCompile(`[✗✘]`), "no"},

	// Standalone ASCII operators (space-bounded to avoid mangling code/hyphens).
	{regexp.MustCompile(`(^| )& `), "${1}and "},
	{regexp.MustCompile(`(^| )\+ `), "${1}plus "},
	{regexp.MustCompile(`(^| )- `), "${1}minus "},
	{regexp.MustCompile(`(^| )= `), "${1}equals "},
}

// normalizeNames applies textNorms until the text stops changing, so it is
// idempotent: normalizing a stored field again yields the same field, and a
// heading's anchor is the same whether it is derived from the text a caller
// sent or from the text the Doc stored. One pass is not enough because a
// match consumes the space after its operator, so in "a - - b" the second
// operator has no leading space left until the next pass. The loop ends:
// each replacement swaps the symbol or name it matched for lowercase words
// no pattern matches, so every pass that changes the text leaves fewer
// matchable symbols behind.
func normalizeNames(s string) string {
	for {
		next := s
		for _, n := range textNorms {
			next = n.re.ReplaceAllString(next, n.repl)
		}
		if next == s {
			return s
		}
		s = next
	}
}

// Inline markdown patterns — applied in order. Chip must go first because
// its parens would confuse the link regex.
var (
	reChip = regexp.MustCompile(`@chip\((\w+):([^)]+)\)`)
	reLink = regexp.MustCompile(`\[([^\]]+)\]\(([^)]+)\)`)
	reBold = regexp.MustCompile(`\*\*(.+?)\*\*`)
	reCode = regexp.MustCompile("`([^`]+)`")
)

// inlineMd converts inline markdown to HTML. Input is plain text (will be
// HTML-escaped), output is trusted HTML.
func inlineMd(s string) template.HTML {
	// The placeholder tokens below are NUL-delimited and swapped back at
	// their first match, so a NUL in the input could forge a token and splice
	// one generated piece into another's attribute. CommonMark's rule for
	// NUL, replace it with U+FFFD, removes the only character a forgery
	// needs; after this line every NUL in s is one this function wrote.
	s = strings.ReplaceAll(s, "\x00", "�")

	var pieces inlinePieces
	s = pieces.lift(s)

	// Escape the remaining text and emphasize it while every generated piece
	// is still a token: italics then never reach into a code span or an href,
	// and an <em> never straddles a piece's closing tag.
	s = emphasize(html.EscapeString(s))

	return template.HTML(pieces.restore(s))
}

// inlinePieces holds the generated HTML of the chips, links, code spans,
// and bold runs inlineMd lifts out of its text, each behind a placeholder
// token, so escaping and emphasis leave their delimiters and markup alone.
type inlinePieces []inlinePiece

// inlinePiece is one lifted piece: the token standing in for it and the
// pre-escaped HTML it is swapped back for.
type inlinePiece struct {
	token string
	html  string
}

// lift swaps every chip, link, code span, and bold run in s for a token, in
// that order: a chip's parens would confuse the link pattern, and a bold
// run may then hold tokens of the pieces before it.
func (p *inlinePieces) lift(s string) string {
	s = p.liftAll(s, reChip, chipHTML)
	s = p.liftAll(s, reLink, linkHTML)
	s = p.liftAll(s, reCode, codeHTML)
	return p.liftAll(s, reBold, boldHTML)
}

// liftAll swaps every match of re in s for a new NUL-delimited token and
// keeps the HTML piece builds from the match's submatches.
func (p *inlinePieces) liftAll(s string, re *regexp.Regexp, piece func([]string) string) string {
	return re.ReplaceAllStringFunc(s, func(m string) string {
		tok := fmt.Sprintf("\x00PH%d\x00", len(*p))
		*p = append(*p, inlinePiece{tok, piece(re.FindStringSubmatch(m))})
		return tok
	})
}

// restore swaps every token in s back for its HTML. A restored piece can
// carry a token of its own, code inside bold say, so it keeps going until a
// pass swaps nothing. Every token occurs once, so this ends.
func (p inlinePieces) restore(s string) string {
	for swapped := true; swapped; {
		swapped = false
		for _, ph := range p {
			if !strings.Contains(s, ph.token) {
				continue
			}
			s = strings.Replace(s, ph.token, ph.html, 1)
			swapped = true
		}
	}
	return s
}

// chipHTML is a chip, @chip(style:text), as a badge.
func chipHTML(p []string) string {
	if p[1] != "" {
		return fmt.Sprintf(
			`<wk-badge variant="%s">%s</wk-badge>`,
			html.EscapeString(p[1]),
			emphasize(html.EscapeString(p[2])),
		)
	}
	return fmt.Sprintf(`<wk-badge>%s</wk-badge>`, emphasize(html.EscapeString(p[2])))
}

// linkHTML is a link, [text](url). A url outside the allowlist stays
// literal text, and so does one holding a placeholder token: the token
// would be swapped back inside the href attribute, and generated markup
// belongs in text content only.
func linkHTML(p []string) string {
	if !LinkHrefAllowed(p[2]) || strings.Contains(p[2], "\x00") {
		return html.EscapeString(p[0])
	}
	return fmt.Sprintf(
		`<a href="%s">%s</a>`,
		html.EscapeString(p[2]),
		emphasize(html.EscapeString(p[1])),
	)
}

// codeHTML is a code span, `text`. Its content is never emphasized, so a
// glob like *.pem prints as written.
func codeHTML(p []string) string {
	return fmt.Sprintf(`<code>%s</code>`, html.EscapeString(p[1]))
}

// boldHTML is a bold run, **text**. The text may hold tokens of the pieces
// lifted before it (a code span or a link inside the bold), which escaping
// leaves intact.
func boldHTML(p []string) string {
	return fmt.Sprintf(`<strong>%s</strong>`, emphasize(html.EscapeString(p[1])))
}

// emphasize wraps each pair of single stars in s in an <em> span. s is
// escaped text that may hold placeholder tokens, which read as word
// characters. A star pairs by CommonMark's flanking rules: it can open when
// it is left-flanking, close when it is right-flanking, and a closer takes
// the nearest opener before it. A star that can do neither, a run of two or
// more, and an opener no closer follows all stay literal, so a bare glob
// such as *.pem prints as written. A backslash does not escape a star:
// present's inline syntax has no escape, so a star after a backslash pairs
// like any other.
func emphasize(s string) string {
	var pairs [][2]int
	open := -1
	for i := 0; i < len(s); i++ {
		if s[i] != '*' {
			continue
		}
		end := i + 1
		for end < len(s) && s[end] == '*' {
			end++
		}
		if end-i == 1 {
			before, after := runeBefore(s, i), runeAfter(s, end)
			switch {
			case open >= 0 && rightFlanking(before, after):
				pairs = append(pairs, [2]int{open, i})
				open = -1
			case leftFlanking(before, after):
				open = i
			}
		}
		i = end - 1
	}
	if len(pairs) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, p := range pairs {
		b.WriteString(s[last:p[0]])
		b.WriteString("<em>")
		b.WriteString(s[p[0]+1 : p[1]])
		b.WriteString("</em>")
		last = p[1] + 1
	}
	b.WriteString(s[last:])
	return b.String()
}

// runeBefore returns the rune ending at byte i of s, or a space at the start:
// CommonMark counts the start and end of the text as whitespace.
func runeBefore(s string, i int) rune {
	if i == 0 {
		return ' '
	}
	r, _ := utf8.DecodeLastRuneInString(s[:i])
	return r
}

// runeAfter returns the rune starting at byte i of s, or a space at the end.
func runeAfter(s string, i int) rune {
	if i >= len(s) {
		return ' '
	}
	r, _ := utf8.DecodeRuneInString(s[i:])
	return r
}

// leftFlanking reports whether a star between before and after can open
// emphasis: it is not followed by whitespace, and when punctuation follows
// it, whitespace or punctuation precedes it.
func leftFlanking(before, after rune) bool {
	return !unicode.IsSpace(after) &&
		(!isMdPunct(after) || unicode.IsSpace(before) || isMdPunct(before))
}

// rightFlanking reports whether a star between before and after can close
// emphasis: the mirror image of leftFlanking.
func rightFlanking(before, after rune) bool {
	return !unicode.IsSpace(before) &&
		(!isMdPunct(before) || unicode.IsSpace(after) || isMdPunct(after))
}

// isMdPunct reports whether r is punctuation as CommonMark defines it: the
// Unicode punctuation and symbol categories.
func isMdPunct(r rune) bool { return unicode.IsPunct(r) || unicode.IsSymbol(r) }

// LinkHrefAllowed reports whether an inline `[text](href)` link in a prose
// field may point at href: http, https, and mailto URLs, plus relative paths
// and fragments (no scheme at all). Anything else, javascript: and data:
// above all, renders as literal text instead of a link, whichever way the
// Doc was authored. It governs inline links only: a `t: html` block is raw
// passthrough by design and is not checked. Whitespace and control
// characters are ignored when reading the scheme, because browsers ignore
// them too and `java\tscript:` would otherwise slip through.
func LinkHrefAllowed(href string) bool {
	h := strings.Map(func(r rune) rune {
		if r <= ' ' || r == 0x7f {
			return -1
		}
		return r
	}, href)
	scheme, _, ok := strings.Cut(h, ":")
	if !ok || strings.ContainsAny(scheme, "/?#") {
		return true
	}
	switch strings.ToLower(scheme) {
	case "http", "https", "mailto":
		return true
	}
	return false
}

// langClass sanitizes a code block's language into a Prism class suffix:
// lowercase [a-z0-9-] only, "text" when empty or fully stripped. webkit's
// enhancer derives the badge from this and skips highlighting for grammars
// it doesn't bundle.
func langClass(lang string) string {
	s := strings.ToLower(lang)
	s = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			return r
		default:
			return -1
		}
	}, s)
	if s == "" {
		return "text"
	}
	return s
}

// SectionAnchor returns the table-of-contents anchor a section with this
// heading renders under: the id of its wk-section and the fragment its TOC
// entry links to. The renderer normalizes names before it derives the id
// (" & " reads "and"), so the anchor does too. Normalization is idempotent,
// so the anchor of a stored heading equals the anchor of the text it came
// from. A heading with no ASCII letter or digit has an empty anchor.
func SectionAnchor(heading string) string { return sectionID(normalizeNames(heading)) }

// NormalizeNames applies the name normalization every rendered prose field
// gets (" & " reads "and", " - " reads "minus"), which is also what a
// compiled Doc's canonical JSON holds. Compare a caller's text against a
// stored field through it.
func NormalizeNames(s string) string { return normalizeNames(s) }

// sectionID derives an anchor ID from a heading.
func sectionID(heading string) string {
	s := strings.ToLower(heading)
	s = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			return r
		case r == ' ', r == '-', r == '_':
			return '-'
		default:
			return -1
		}
	}, s)
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	return strings.Trim(s, "-")
}

var (
	docTemplate    *template.Template
	blockTemplates *template.Template
)

// maxBlockDepth is how deep blocks nest. A container (columns, details)
// holds plain blocks only, so a nested block sits at depth 1 and nothing
// sits below it.
const maxBlockDepth = 1

// isContainer reports whether b holds other blocks.
func isContainer(b Block) bool {
	return b.T == "columns" || b.T == "details"
}

func renderError(msg string) template.HTML {
	return template.HTML(fmt.Sprintf(`<!-- render error: %s -->`, html.EscapeString(msg)))
}

// renderBlockAt renders one block at a nesting depth. Past the depth limit,
// or a container below the top level, it emits an error comment instead of
// recursing: validateBlocks refuses such a Doc before it gets here, so this
// is the guard for a Block built in Go that skipped validation.
func renderBlockAt(b Block, depth int) template.HTML {
	if depth > maxBlockDepth || (depth > 0 && isContainer(b)) {
		return renderError(b.T + " block nested too deep")
	}
	var buf bytes.Buffer
	if err := blockTemplates.ExecuteTemplate(&buf, "block-"+b.T, b); err != nil {
		return renderError(err.Error())
	}
	return template.HTML(buf.String())
}

func init() {
	// renderBlock and renderNested read blockTemplates when a template runs,
	// never at parse time, so the block templates can call them to render
	// the blocks a container holds.
	funcs := template.FuncMap{
		"inlineMd":     inlineMd,
		"sectionID":    sectionID,
		"langClass":    langClass,
		"rawHTML":      func(s string) template.HTML { return template.HTML(s) },
		"chartSpec":    chartSpec,
		"diagramSpec":  diagramSpec,
		"spokenTone":   spokenTone,
		"frameAttr":    frameAttr,
		"renderBlock":  func(b Block) template.HTML { return renderBlockAt(b, 0) },
		"renderNested": func(b Block) template.HTML { return renderBlockAt(b, 1) },
		"dataLayout":   func(s Section) string { return s.dataLayout() },
		"accentRole":   accentRole,
	}

	blockTemplates = template.Must(
		template.New("blocks").Funcs(funcs).Parse(blockTemplatesSrc),
	)
	docTemplate = template.Must(
		template.New("doc").Funcs(funcs).Parse(docTemplateSrc),
	)
}

const docTemplateSrc = `{{with .Chrome}}<script type="application/json" class="deck-chrome">{{.}}</script>
{{end}}<h1 class="brief-title" data-fixation>{{.Title}}</h1>
{{- with .Meta}}
<div class="brief-meta">{{.}}</div>
{{- end}}
{{- if .Deck}}{{with .Presenter}}
<div class="brief-presenter">{{.}}</div>
{{- end}}{{end}}
{{- with .Summary}}
<div class="brief-summary" data-fixation>{{inlineMd .}}</div>
{{- end}}
{{- with .Chips}}
<div class="chip-row">
{{- range .}}
  <wk-badge{{with .Style}} variant="{{.}}"{{end}}>{{.Text}}</wk-badge>
{{- end}}
</div>
{{- end}}
{{- if gt (len .Sections) 1}}
<wk-toc>
  <wk-toc-title>Sections</wk-toc-title>
  <ul data-fixation>
{{- range .Sections}}
    <li><a href="#{{sectionID .Heading}}">{{.Heading}}</a></li>
{{- end}}
  </ul>
</wk-toc>
{{- end}}
{{- range .Sections}}
<wk-section id="{{sectionID .Heading}}"{{with dataLayout .}} data-layout="{{.}}"{{end}}{{with .Tone}} data-tone="{{.}}" style="--slide-accent: var(--{{.}})"{{end}}{{if .Reveal}} data-reveal="true"{{end}}>
  <wk-section-heading data-fixation>{{.Heading}}</wk-section-heading>
{{- range .Blocks}}
  {{renderBlock .}}
{{- end}}
{{- with .Notes}}
  <template class="deck-notes">{{inlineMd .}}</template>
{{- end}}
</wk-section>
{{- end}}`

const blockTemplatesSrc = `{{define "block-p"}}<p data-fixation>{{inlineMd .Text}}</p>{{end}}

{{define "block-h3"}}<wk-section-subheading data-fixation>{{.Text}}</wk-section-subheading>{{end}}

{{define "block-callout"}}<wk-callout{{with .Severity}} variant="{{.}}"{{end}} data-fixation>{{inlineMd .Text}}</wk-callout>{{end}}

{{define "block-table"}}<wk-table><table>
  <thead><tr>{{range .Cols}}<th>{{.}}</th>{{end}}</tr></thead>
  <tbody data-fixation>
{{- range .Rows}}
    <tr>{{range .}}<td>{{inlineMd .}}</td>{{end}}</tr>
{{- end}}
  </tbody>
</table></wk-table>{{end}}

{{define "block-kv"}}<wk-kv>{{range .KV}}<wk-kv-row><wk-kv-label>{{inlineMd .K}}</wk-kv-label><wk-kv-value>{{inlineMd .V}}</wk-kv-value></wk-kv-row>
{{end}}</wk-kv>{{end}}

{{define "block-list"}}{{if .Ordered}}<ol class="brief-list">
{{- range .Items}}
  <li>{{inlineMd .}}</li>
{{- end}}
</ol>{{else}}<ul class="brief-list">
{{- range .Items}}
  <li>{{inlineMd .}}</li>
{{- end}}
</ul>{{end}}{{end}}

{{define "block-panel"}}<wk-panel{{with .Accent}} style="border-left: 3px solid var(--{{accentRole .}})"{{end}}>
  <wk-panel-title>{{.Title}}</wk-panel-title>
{{- with .Subtitle}}
  <wk-panel-subtitle>{{inlineMd .}}</wk-panel-subtitle>
{{- end}}
</wk-panel>{{end}}

{{define "block-progress"}}<wk-progress>
  <wk-progress-bar><wk-progress-fill style="width:{{.Percent}}%"></wk-progress-fill></wk-progress-bar>
{{- if or .Label .Note}}
  <wk-progress-label>{{.Label}}{{if and .Label .Note}}: {{end}}{{.Note}}</wk-progress-label>
{{- end}}
</wk-progress>{{end}}

{{define "block-graph"}}<wk-panel>
  <div id="cy-graph" class="cy-container"></div>
</wk-panel>{{end}}

{{define "block-chart"}}<div class="present-chart{{if eq .Kind "ribbon"}} is-ribbon{{end}}"{{with .Title}} data-chart-title="{{.}}"{{end}}{{frameAttr .}}{{with .Steps}} data-steps="{{len .}}"{{end}}>
  <div class="present-chart-canvas"><canvas></canvas></div>
  <script type="application/json" class="chart-spec">{{chartSpec .}}</script>
{{- with .Steps}}
  <ol class="present-steps">
{{- range .}}
    <li data-fixation>{{inlineMd .Caption}}</li>
{{- end}}
  </ol>
{{- end}}
</div>{{end}}

{{define "block-code"}}<pre class="wk-code-block"><code class="language-{{langClass .Lang}}">{{.Text}}</code></pre>{{end}}

{{define "block-html"}}{{rawHTML .Text}}{{end}}

{{define "block-columns"}}<wk-columns cols="{{len .Columns}}">
{{- range .Columns}}
  <wk-col>
{{- range .}}
    {{renderNested .}}
{{- end}}
  </wk-col>
{{- end}}
</wk-columns>{{end}}

{{define "block-stat"}}<wk-stat>
  <wk-stat-value>{{.Value}}</wk-stat-value>
  <wk-stat-label data-fixation>{{inlineMd .Label}}</wk-stat-label>
{{- with .Subtitle}}
  <wk-stat-sub data-fixation>{{inlineMd .}}</wk-stat-sub>
{{- end}}
</wk-stat>{{end}}

{{define "block-quote"}}<blockquote>
  <p data-fixation>{{inlineMd .Text}}</p>
{{- with .Cite}}
  <cite>{{inlineMd .}}</cite>
{{- end}}
</blockquote>{{end}}

{{define "block-details"}}<details>
  <summary data-fixation>{{inlineMd .Summary}}</summary>
{{- range .Blocks}}
  {{renderNested .}}
{{- end}}
</details>{{end}}

{{define "block-image"}}<wk-figure{{frameAttr .}}>
  <img src="{{.Src}}" alt="{{.Alt}}" loading="lazy">
{{- with .Caption}}
  <wk-figcaption data-fixation>{{inlineMd .}}</wk-figcaption>
{{- end}}
</wk-figure>{{end}}

{{define "block-diagram"}}<div class="present-diagram"{{with .Steps}} data-steps="{{len .}}"{{end}}>
  <div class="present-diagram-canvas"></div>
  <script type="application/json" class="diagram-spec">{{diagramSpec .}}</script>
{{- with .Key}}
  <div class="present-diagram-key">
    <span class="present-sr-only">Key</span>
    <ul role="list">
{{- range .}}
      <li><span class="present-diagram-swatch tone-{{.Tone}}" aria-hidden="true"></span><span class="present-sr-only">{{spokenTone .Tone}}, </span>{{.Label}}</li>
{{- end}}
    </ul>
  </div>
{{- end}}
{{- with .Caption}}
  <p class="present-diagram-caption" data-fixation>{{inlineMd .}}</p>
{{- end}}
{{- with .Steps}}
  <ol class="present-steps">
{{- range .}}
    <li data-fixation>{{inlineMd .Caption}}</li>
{{- end}}
  </ol>
{{- end}}
</div>{{end}}

{{define "block-terminal"}}<div class="present-terminal wk-code-block" data-session="{{.Session}}"{{with .Cmd}} data-cmd="{{.}}"{{end}}{{with .Cwd}} data-cwd="{{.}}"{{end}}{{with .Prefill}} data-prefill="{{.}}"{{end}}{{with .TerminalRows}} data-rows="{{.}}"{{end}}>
  <div class="wk-code-controls">
    <span class="wk-code-lang">live: {{.Session}}</span>
    <span class="present-terminal-status" aria-live="polite"></span>
    <button type="button" class="present-terminal-run">Run</button>
    <button type="button" class="present-terminal-kill">Kill</button>
  </div>
  <div class="present-terminal-canvas"></div>
</div>{{end}}`

// normalize applies name normalization to every text field in the Doc so
// names like JIRA render as words, not spelled-out acronyms. Code blocks are
// left alone: their text is verbatim, and turning `a & b` into `a and b`
// would change the program shown.
func (d *Doc) normalize() {
	d.Summary = normalizeNames(d.Summary)
	d.Meta = normalizeNames(d.Meta)
	d.Presenter = normalizeNames(d.Presenter)
	d.Footer = normalizeNames(d.Footer)
	for i := range d.Chips {
		d.Chips[i].Text = normalizeNames(d.Chips[i].Text)
	}
	for i := range d.Sections {
		d.Sections[i].Heading = normalizeNames(d.Sections[i].Heading)
		d.Sections[i].Notes = normalizeNames(d.Sections[i].Notes)
		normalizeBlocks(d.Sections[i].Blocks, 0)
	}
}

// normalizeBlocks normalizes every text field of blocks in place, following
// a container into the blocks it holds down to maxBlockDepth.
func normalizeBlocks(blocks []Block, depth int) {
	_ = eachBlock(blocks, depth, func(b *Block) error {
		normalizeBlock(b)
		return nil
	})
}

// normalizeBlock normalizes one block's prose fields. A code block's text
// is verbatim, and a stat's Value is a figure shown verbatim: its symbols
// are the point ("4×", "≈ 40%"), so neither is normalized like prose. A
// terminal block's command, directory, and prefill are verbatim too, only
// trimmed, so a blank directory means serve's default.
func normalizeBlock(b *Block) {
	if b.T == "code" {
		return
	}
	if b.T == "terminal" {
		b.Cmd = strings.TrimSpace(b.Cmd)
		b.Cwd = strings.TrimSpace(b.Cwd)
		b.Prefill = strings.TrimSpace(b.Prefill)
		return
	}
	b.Text = normalizeNames(b.Text)
	b.Title = normalizeNames(b.Title)
	b.Subtitle = normalizeNames(b.Subtitle)
	b.Label = normalizeNames(b.Label)
	b.Note = normalizeNames(b.Note)
	b.Cite = normalizeNames(b.Cite)
	b.Summary = normalizeNames(b.Summary)
	b.Alt = normalizeNames(b.Alt)
	b.Caption = normalizeNames(b.Caption)
	for k := range b.Items {
		b.Items[k] = normalizeNames(b.Items[k])
	}
	for k := range b.Steps {
		b.Steps[k].Caption = normalizeNames(b.Steps[k].Caption)
	}
	for k := range b.KV {
		b.KV[k].K = normalizeNames(b.KV[k].K)
		b.KV[k].V = normalizeNames(b.KV[k].V)
	}
	for k := range b.Cols {
		b.Cols[k] = normalizeNames(b.Cols[k])
	}
	for k := range b.Rows {
		for l := range b.Rows[k] {
			b.Rows[k][l] = normalizeNames(b.Rows[k][l])
		}
	}
}

// EachBlock calls fn on every block of the Doc in document order, the
// blocks a container holds included, and stops at the first error. The
// MCP tools use it to rewrite image sources before a Doc is compiled.
func (d *Doc) EachBlock(fn func(*Block) error) error {
	for i := range d.Sections {
		if err := eachBlock(d.Sections[i].Blocks, 0, fn); err != nil {
			return err
		}
	}
	return nil
}

// eachBlock visits blocks and what their containers hold, down to
// maxBlockDepth, the depth the renderer follows.
func eachBlock(blocks []Block, depth int, fn func(*Block) error) error {
	if depth > maxBlockDepth {
		return nil
	}
	for i := range blocks {
		b := &blocks[i]
		if err := fn(b); err != nil {
			return err
		}
		for k := range b.Columns {
			if err := eachBlock(b.Columns[k], depth+1, fn); err != nil {
				return err
			}
		}
		if err := eachBlock(b.Blocks, depth+1, fn); err != nil {
			return err
		}
	}
	return nil
}

// chartSpec marshals a chart block to the JSON spec the client-side chart
// bootstrap reads to build the Chart.js instance. It is embedded inside a <script type="application/json"> island,
// which html/template treats as a script context — so we return template.JS to
// emit the JSON verbatim instead of letting the escaper re-encode it as a JS
// string literal. encoding/json already escapes <, >, & to \u-escapes, so an
// injected </script> in the data stays inert and cannot break out of the tag.
func chartSpec(b Block) template.JS {
	spec := struct {
		Kind   string        `json:"kind"`
		Title  string        `json:"title,omitempty"`
		Unit   string        `json:"unit,omitempty"`
		XUnit  string        `json:"xunit,omitempty"`
		Series []ChartSeries `json:"series"`
		Flows  []ChartFlow   `json:"flows,omitempty"`
		Order  string        `json:"order,omitempty"`
	}{Kind: b.Kind, Title: b.Title, Unit: b.Unit, XUnit: b.XUnit, Series: b.Series, Flows: b.Flows, Order: b.Order}
	out, err := json.Marshal(spec)
	if err != nil {
		return template.JS(`{"kind":"","series":[]}`)
	}
	return template.JS(out)
}

// frameAttr is the data-frame attribute a block carries when its Doc sets
// frame: "true" or "false" as written, so the stylesheet can key on
// either (a chart keeps its card on true, an image drops its border on
// false), and nothing when the field is absent.
func frameAttr(b Block) template.HTMLAttr {
	if b.Frame == nil {
		return ""
	}
	return template.HTMLAttr(fmt.Sprintf(` data-frame="%t"`, *b.Frame))
}

// diagramSpec is the JSON island a diagram block carries for the browser:
// the direction, every group, node, and edge, and the steps with their
// focus ids (the captions ride in the HTML list too, for the deck and
// read-aloud). Emitted verbatim like chartSpec, with the same escaping.
func diagramSpec(b Block) template.JS {
	spec := struct {
		Direction string         `json:"direction,omitempty"`
		Groups    []DiagramGroup `json:"groups,omitempty"`
		Nodes     []DiagramNode  `json:"nodes"`
		Edges     []DiagramEdge  `json:"edges,omitempty"`
		Steps     []Step         `json:"steps,omitempty"`
	}{Direction: b.Direction, Groups: b.Groups, Nodes: b.Nodes, Edges: b.Edges, Steps: b.Steps}
	out, err := json.Marshal(spec)
	if err != nil {
		return template.JS(`{"nodes":[]}`)
	}
	return template.JS(out)
}

// spokenTone is the colour a key item's tone is read aloud as: the tone's
// name, but grey for neutral, which names no colour a listener sees.
func spokenTone(tone string) string {
	if tone == "neutral" {
		return "grey"
	}
	return tone
}

// accentAliases are accent names older pages carry outside the palette
// roles, each mapped to the role it stands for. The alias is accepted on
// input and rendered as the role, so a page's HTML carries only names webkit
// declares for every family. Pages rendered before the mapping store
// var(--terracotta) in their HTML; shell.html declares that name as
// --primary so they keep resolving until a rerender rewrites them (MAD-371).
var accentAliases = map[string]string{"terracotta": "primary"}

// validAccent reports whether name may follow a panel's accent field: a
// palette role every family resolves, or a legacy alias.
func validAccent(name string) bool {
	_, alias := accentAliases[name]
	return alias || webkit.IsRole(name)
}

// accentRole returns the palette role a panel accent renders as: the role an
// alias stands for, or the name itself.
func accentRole(name string) string {
	if role, ok := accentAliases[name]; ok {
		return role
	}
	return name
}

// isGraph reports whether b places the page's graph.
func isGraph(b Block) bool { return b.T == "graph" }

// countGraphs counts the graph blocks in blocks and in the columns they
// hold. A details block never holds one, so it is not looked into.
func countGraphs(blocks []Block) int {
	n := 0
	for _, b := range blocks {
		if isGraph(b) {
			n++
		}
		for _, col := range b.Columns {
			n += countGraphs(col)
		}
	}
	return n
}

// validateBlocks returns an error for the first block the renderer refuses:
// a panel accent the palette does not define (the way validateTones does for
// graph nodes), a columns block with other than two or three columns, a
// details block without a summary or without blocks, a container below the
// top level, since a container holds plain blocks only, a graph inside a
// details block, where a closed disclosure would hide the page's one graph,
// a stepped chart or diagram or a terminal inside a details block for the
// same reason, and a chart, diagram, image, or terminal its own validator
// refuses. A graph and a terminal may sit in a column.
func validateBlocks(blocks []Block, depth int) error {
	for _, b := range blocks {
		if depth > 0 && isContainer(b) {
			return fmt.Errorf("%s block: not allowed inside a columns or details block", b.T)
		}
		if err := validateFieldHomes(b); err != nil {
			return err
		}
		switch b.T {
		case "panel":
			if b.Accent != "" && !validAccent(b.Accent) {
				return fmt.Errorf(
					"panel %q: unknown accent %q (want one of %s)",
					b.Title, b.Accent, strings.Join(webkit.Roles(), ", "),
				)
			}
		case "columns":
			if n := len(b.Columns); n < 2 || n > 3 {
				return fmt.Errorf("columns block: want 2 or 3 columns in cols, got %d", n)
			}
			for _, col := range b.Columns {
				if err := validateBlocks(col, depth+1); err != nil {
					return err
				}
			}
		case "details":
			if err := validateDetails(b, depth); err != nil {
				return err
			}
		case "image":
			if err := validateImage(b); err != nil {
				return err
			}
		case "chart":
			if err := validateChart(b); err != nil {
				return err
			}
		case "diagram":
			if err := validateDiagram(b); err != nil {
				return err
			}
		case "terminal":
			if err := validateTerminal(b); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateDetails refuses a details block without a summary or blocks, and
// one holding a block a closed disclosure would hide: the page's graph, a
// stepped chart or diagram, or a live terminal. What it holds is then
// validated one level down.
func validateDetails(b Block, depth int) error {
	if strings.TrimSpace(b.Summary) == "" {
		return errors.New("details block: summary is required")
	}
	if len(b.Blocks) == 0 {
		return fmt.Errorf("details %q: blocks is empty", b.Summary)
	}
	if slices.ContainsFunc(b.Blocks, isGraph) {
		return fmt.Errorf("graph block: not allowed inside a details block (%q)", b.Summary)
	}
	if k := slices.IndexFunc(b.Blocks, hasSteps); k >= 0 {
		return fmt.Errorf(
			"%s steps: not allowed inside a details block (%q)", b.Blocks[k].T, b.Summary,
		)
	}
	if slices.ContainsFunc(b.Blocks, isTerminal) {
		return fmt.Errorf("terminal block: not allowed inside a details block (%q)", b.Summary)
	}
	return validateBlocks(b.Blocks, depth+1)
}

// Bounds of a terminal block's rows: below the minimum a TUI has no room
// to draw, above the maximum the terminal outgrows a slide.
const (
	TerminalMinRows = 8
	TerminalMaxRows = 60
)

// TerminalSessionMaxLen is the longest terminal session name, in bytes.
const TerminalSessionMaxLen = 32

// TerminalPrefillMaxLen is the longest prefill a terminal block types into
// its session, in characters, counted after trimming.
const TerminalPrefillMaxLen = 512

// terminalSession is the shape of a terminal session name: it is a path
// segment of the attach route and a key serve holds the session under.
var terminalSession = regexp.MustCompile(
	fmt.Sprintf(`^[a-z0-9-]{1,%d}$`, TerminalSessionMaxLen),
)

// ValidTerminalSession reports whether name may name a terminal session:
// 1 to TerminalSessionMaxLen of a-z, 0-9, and -.
func ValidTerminalSession(name string) bool { return terminalSession.MatchString(name) }

// isTerminal reports whether b is a live terminal block.
func isTerminal(b Block) bool { return b.T == "terminal" }

// validateTerminal refuses a terminal block without a valid session name
// and a rows value outside TerminalMinRows..TerminalMaxRows; 0 leaves the
// height to the browser, and a prefill validatePrefill refuses. A session
// is an identifier, so it is never trimmed: a blank one is missing and a
// padded one is refused. Cmd and Cwd are free text.
func validateTerminal(b Block) error {
	if strings.TrimSpace(b.Session) == "" {
		return errors.New("terminal block: session is required")
	}
	if !ValidTerminalSession(b.Session) {
		return fmt.Errorf(
			"terminal %q: session must be 1 to %d of a-z, 0-9, and -",
			b.Session, TerminalSessionMaxLen,
		)
	}
	if r := b.TerminalRows; r != 0 && (r < TerminalMinRows || r > TerminalMaxRows) {
		return fmt.Errorf(
			"terminal %q: rows %d is outside %d to %d",
			b.Session, r, TerminalMinRows, TerminalMaxRows,
		)
	}
	return validatePrefill(b)
}

// validatePrefill refuses a prefill that is more than one line or longer
// than TerminalPrefillMaxLen once trimmed. It is typed as keystrokes, so a
// newline would run it and a control character would act as a key.
func validatePrefill(b Block) error {
	prefill := strings.TrimSpace(b.Prefill)
	if strings.ContainsFunc(prefill, unicode.IsControl) {
		return fmt.Errorf("terminal %q: prefill must be one line", b.Session)
	}
	if n := utf8.RuneCountInString(prefill); n > TerminalPrefillMaxLen {
		return fmt.Errorf(
			"terminal %q: prefill is %d characters, at most %d",
			b.Session, n, TerminalPrefillMaxLen,
		)
	}
	return nil
}

// validateFieldHomes refuses a field set on a block type that does not
// read it, so an author learns the field moved nothing: the diagram's
// nodes, groups, edges, direction, and key on any other block, the terminal's
// session, cmd, cwd, prefill, and rows height on any other block, the cols
// and the rows of cells a terminal shares wire keys with on a terminal,
// where its rows height would shadow the cells, and frame on anything but a
// chart, an image, or a diagram, whose own validator refuses it.
func validateFieldHomes(b Block) error {
	if b.T != "diagram" &&
		(len(b.Nodes) > 0 || len(b.Groups) > 0 || len(b.Edges) > 0 || b.Direction != "" || len(b.Key) > 0) {
		return fmt.Errorf(
			"%s block: nodes, groups, edges, direction, and key are diagram fields", b.T,
		)
	}
	if b.T != "terminal" &&
		(b.Session != "" || b.Cmd != "" || b.Cwd != "" || b.Prefill != "" || b.TerminalRows != 0) {
		return fmt.Errorf(
			"%s block: session, cmd, cwd, prefill, and a rows height are terminal fields", b.T,
		)
	}
	if b.T == "terminal" && (len(b.Cols) > 0 || len(b.Columns) > 0 || len(b.Rows) > 0) {
		return errors.New("terminal block: cols and rows of cells are table and columns fields")
	}
	if b.Frame != nil && b.T != "chart" && b.T != "image" && b.T != "diagram" {
		return fmt.Errorf("%s block: frame is a chart or image field", b.T)
	}
	if b.Note != "" && b.T != "progress" {
		return fmt.Errorf("%s block: note is a progress field", b.T)
	}
	return nil
}

// hasSteps reports whether b is a chart or a diagram that walks through
// steps.
func hasSteps(b Block) bool { return (b.T == "chart" || b.T == "diagram") && len(b.Steps) > 0 }

// validateChart refuses a kind outside chartKinds, a step without a
// caption, a series step outside 1..len(steps) or on a chart without
// steps, steps on a sparkline (a 56 px strip with no room for captions),
// a series step on a doughnut, a sankey, or a ribbon, which draw no
// series by step (the first series only, flows, or periods), an order on
// any kind but ribbon, and a ribbon that breaks validateRibbon's rules.
func validateChart(b Block) error {
	if b.Kind != "" && !slices.Contains(chartKinds, b.Kind) {
		return fmt.Errorf(
			"chart %q: unknown kind %q (want one of %s)",
			b.Title, b.Kind, strings.Join(chartKinds, ", "),
		)
	}
	if b.Order != "" && b.Kind != "ribbon" {
		return fmt.Errorf("chart %q: order is a ribbon field", b.Title)
	}
	if len(b.Steps) > 0 && b.Kind == "sparkline" {
		return fmt.Errorf("chart %q: a sparkline cannot carry steps", b.Title)
	}
	for k, st := range b.Steps {
		if strings.TrimSpace(st.Caption) == "" {
			return fmt.Errorf("chart %q: step %d has no caption", b.Title, k+1)
		}
		if len(st.Focus) > 0 {
			return fmt.Errorf(
				"chart %q: step %d names focus, which only a diagram takes",
				b.Title,
				k+1,
			)
		}
	}
	for _, s := range b.Series {
		if s.Step == 0 {
			continue
		}
		if len(b.Steps) == 0 {
			return fmt.Errorf(
				"chart %q: series %q names step %d but the chart has no steps",
				b.Title,
				s.Name,
				s.Step,
			)
		}
		if s.Step < 1 || s.Step > len(b.Steps) {
			return fmt.Errorf(
				"chart %q: series %q step %d: want 1 to %d",
				b.Title,
				s.Name,
				s.Step,
				len(b.Steps),
			)
		}
		if b.Kind == "doughnut" {
			return fmt.Errorf(
				"chart %q: a doughnut draws its first series only, so a series cannot carry a step",
				b.Title,
			)
		}
		if b.Kind == "sankey" {
			return fmt.Errorf(
				"chart %q: a sankey draws flows, not series, so a series cannot carry a step",
				b.Title,
			)
		}
		if b.Kind == "ribbon" {
			return fmt.Errorf(
				"chart %q: a ribbon walks its periods, so a series cannot carry a step",
				b.Title,
			)
		}
	}
	if b.Kind == "ribbon" {
		return validateRibbon(b)
	}
	return nil
}

// validateRibbon refuses a ribbon chart whose order is not rank or given,
// a series validateRibbonSeries refuses, series whose periods disagree on
// their order, and a step count that differs from the period count: a
// ribbon's steps are its periods, one caption each.
func validateRibbon(b Block) error {
	if b.Order != "" && !slices.Contains(ribbonOrders, b.Order) {
		return fmt.Errorf(
			"chart %q: unknown order %q (want %s)",
			b.Title, b.Order, strings.Join(ribbonOrders, " or "),
		)
	}
	if err := validateRibbonSeries(b.Series); err != nil {
		return fmt.Errorf("chart %q: %w", b.Title, err)
	}
	periods, err := ribbonPeriods(b.Series)
	if err != nil {
		return fmt.Errorf("chart %q: %w", b.Title, err)
	}
	if n := len(b.Steps); n > 0 && n != len(periods) {
		return fmt.Errorf(
			"chart %q: a ribbon takes one caption per period (captions: %d, periods: %d)",
			b.Title, n, len(periods),
		)
	}
	return nil
}

// validateRibbonSeries refuses more series than the palette has colours,
// a series without a name (the legend and the segment labels need one),
// two series with the same name (the legend could not tell them apart), a
// point without an x (the period) or with a negative y (a segment has no
// height below zero), a period repeated inside one series (the layout
// keeps one value per period), and a column total that overflows a float
// (the layout would draw nothing).
func validateRibbonSeries(series []ChartSeries) error {
	if len(series) > ribbonMaxSeries {
		return fmt.Errorf(
			"a ribbon takes at most %d series (the palette's series colours), got %d: fold the rest into one",
			ribbonMaxSeries,
			len(series),
		)
	}
	names := map[string]bool{}
	totals := map[string]float64{}
	for i, s := range series {
		name := strings.TrimSpace(s.Name)
		if name == "" {
			return fmt.Errorf("series %d has no name", i+1)
		}
		if names[name] {
			return fmt.Errorf("two series are named %q", name)
		}
		names[name] = true
		seen := map[string]bool{}
		for j, p := range s.Points {
			if strings.TrimSpace(p.X) == "" {
				return fmt.Errorf("series %q point %d has no x (the period)", s.Name, j+1)
			}
			if seen[p.X] {
				return fmt.Errorf("series %q repeats period %q", s.Name, p.X)
			}
			seen[p.X] = true
			if p.Y < 0 {
				return fmt.Errorf("series %q at %s is %v, want 0 or more", s.Name, p.X, p.Y)
			}
			totals[p.X] += p.Y
			if math.IsInf(totals[p.X], 0) {
				return fmt.Errorf("the %s column total is too large to draw", p.X)
			}
		}
	}
	return nil
}

// ribbonPeriods lists a ribbon chart's periods: every distinct x across
// the series, in order of first appearance. The client's layout walks the
// series the same way, so step k of a stepped ribbon is period k on both
// sides. A series has to name its periods in that order: with a [Q2, Q3]
// and then b [Q1, Q2, Q3] the columns would run Q2, Q3, Q1 and every
// caption would land on the wrong period, so b is refused.
func ribbonPeriods(series []ChartSeries) ([]string, error) {
	var periods []string
	for _, s := range series {
		last := -1
		for _, p := range s.Points {
			k := slices.Index(periods, p.X)
			if k < 0 {
				k = len(periods)
				periods = append(periods, p.X)
			}
			if k < last {
				return nil, fmt.Errorf(
					"series %q lists %q before %q, an earlier series the other way round (put every period in the first series, y 0 for a gap)",
					s.Name,
					periods[last],
					p.X,
				)
			}
			last = k
		}
	}
	return periods, nil
}

// Caps on a diagram's text, in runes: a node label keeps to two lines in
// its box (at most 240 px wide, 190 in the compact form), a node text
// wraps to two lines, an edge label sets the gap between two layers, a
// group label sets the group's least width, and a key label keeps the key
// to one or two rows under the diagram.
const (
	diagramMaxLabel     = 32
	diagramMaxText      = 60
	diagramMaxEdgeLabel = 24
	diagramMaxKeyLabel  = 24
)

// diagramIDPattern is what a diagram id may be: a plain token, since ids
// land in SVG class names and in the layout's keys.
var diagramIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

// diagramName names a diagram in an error: its caption cut to 40 runes,
// or, with no caption, its first node, so the author can find the block.
func diagramName(b Block) string {
	if c := strings.TrimSpace(b.Caption); c != "" {
		if r := []rune(c); len(r) > 40 {
			c = string(r[:40]) + "\u2026"
		}
		return fmt.Sprintf("diagram %q", c)
	}
	if len(b.Nodes) > 0 {
		return fmt.Sprintf("diagram (first node %q)", b.Nodes[0].ID)
	}
	return "diagram"
}

// validateDiagram refuses a diagram the browser could not lay out or walk:
// an unknown direction, no nodes or more than diagramMaxNodes, more than
// diagramMaxGroups groups, a frame (a diagram never has a card), an id used
// twice across nodes and groups, and whatever validateDiagramGroups,
// validateDiagramNodes, validateDiagramEdges, validateDiagramKey, and
// validateDiagramSteps refuse.
func validateDiagram(b Block) error {
	name := diagramName(b)
	if b.Direction != "" && !slices.Contains(diagramDirections, b.Direction) {
		return fmt.Errorf(
			"%s: unknown direction %q (want %s)",
			name,
			b.Direction,
			strings.Join(diagramDirections, " or "),
		)
	}
	if len(b.Nodes) == 0 {
		return fmt.Errorf("%s: needs at least one node", name)
	}
	if len(b.Nodes) > diagramMaxNodes {
		return fmt.Errorf(
			"%s: %d nodes, at most %d (split the picture over slides)",
			name,
			len(b.Nodes),
			diagramMaxNodes,
		)
	}
	if len(b.Groups) > diagramMaxGroups {
		return fmt.Errorf("%s: %d groups, at most %d", name, len(b.Groups), diagramMaxGroups)
	}
	if b.Frame != nil {
		return fmt.Errorf("%s: frame is a chart or image field (a diagram never has a card)", name)
	}
	ids, err := diagramIDs(b)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	for _, check := range []func(Block, map[string]string) error{
		validateDiagramGroups, validateDiagramNodes, validateDiagramEdges, validateDiagramKey,
		validateDiagramSteps,
	} {
		if err := check(b, ids); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

// diagramIDs maps every group and node id to "group" or "node", refusing
// an id that is not a plain token or one used twice: a step's focus names
// either, so they share one namespace.
func diagramIDs(b Block) (map[string]string, error) {
	ids := map[string]string{}
	add := func(id, what string, k int) error {
		if strings.TrimSpace(id) == "" {
			return fmt.Errorf("%s %d has no id", what, k+1)
		}
		if !diagramIDPattern.MatchString(id) {
			return fmt.Errorf(
				"%s %d: id %q is not a plain token (letters, digits, _ and -, starting with a letter or digit)",
				what,
				k+1,
				id,
			)
		}
		if ids[id] != "" {
			return fmt.Errorf("id %q is used twice", id)
		}
		ids[id] = what
		return nil
	}
	for k, g := range b.Groups {
		if err := add(g.ID, "group", k); err != nil {
			return nil, err
		}
	}
	for k, n := range b.Nodes {
		if err := add(n.ID, "node", k); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// runesOver reports whether s has more than max runes.
func runesOver(s string, max int) bool { return len([]rune(s)) > max }

// validateDiagramGroups refuses a group without a label or with one past
// diagramMaxLabel runes, with an unknown tone, whose parent is not a group,
// nested past diagramMaxDepth (which also catches parents that loop), or
// holding no node and no group.
func validateDiagramGroups(b Block, ids map[string]string) error {
	parent := map[string]string{}
	members := map[string]int{}
	for _, g := range b.Groups {
		parent[g.ID] = g.Group
		members[g.Group]++
	}
	for _, n := range b.Nodes {
		members[n.Group]++
	}
	for _, g := range b.Groups {
		if strings.TrimSpace(g.Label) == "" {
			return fmt.Errorf("group %q has no label", g.ID)
		}
		if runesOver(g.Label, diagramMaxLabel) {
			return fmt.Errorf("group %q: label is over %d characters", g.ID, diagramMaxLabel)
		}
		if g.Tone != "" && !validTone(g.Tone) {
			return fmt.Errorf(
				"group %q: unknown tone %q (want one of %s)",
				g.ID,
				g.Tone,
				strings.Join(graphTones, ", "),
			)
		}
		if g.Group != "" && ids[g.Group] != "group" {
			return fmt.Errorf("group %q: parent %q is not a group", g.ID, g.Group)
		}
		depth := 0
		for p := g.Group; p != ""; p = parent[p] {
			depth++
			if depth >= diagramMaxDepth {
				return fmt.Errorf(
					"group %q: groups nest at most %d deep (or its parents loop)",
					g.ID,
					diagramMaxDepth,
				)
			}
		}
		if members[g.ID] == 0 {
			return fmt.Errorf("group %q holds no node and no group", g.ID)
		}
	}
	return nil
}

// validateDiagramNodes refuses a node without a label, with a label or
// text past the caps, with an unknown kind or tone, or in a group that is
// not one.
func validateDiagramNodes(b Block, ids map[string]string) error {
	for _, n := range b.Nodes {
		if strings.TrimSpace(n.Label) == "" {
			return fmt.Errorf("node %q has no label", n.ID)
		}
		if runesOver(n.Label, diagramMaxLabel) {
			return fmt.Errorf(
				"node %q: label is over %d characters (put the rest in text)",
				n.ID,
				diagramMaxLabel,
			)
		}
		if runesOver(n.Text, diagramMaxText) {
			return fmt.Errorf("node %q: text is over %d characters", n.ID, diagramMaxText)
		}
		if n.Kind != "" && !slices.Contains(diagramKinds, n.Kind) {
			return fmt.Errorf(
				"node %q: unknown kind %q (want one of %s)",
				n.ID,
				n.Kind,
				strings.Join(diagramKinds, ", "),
			)
		}
		if n.Tone != "" && !validTone(n.Tone) {
			return fmt.Errorf(
				"node %q: unknown tone %q (want one of %s)",
				n.ID,
				n.Tone,
				strings.Join(graphTones, ", "),
			)
		}
		if n.Group != "" && ids[n.Group] != "group" {
			return fmt.Errorf("node %q: group %q is not a group", n.ID, n.Group)
		}
	}
	return nil
}

// validateDiagramEdges refuses an edge whose ends are not two different
// nodes (a group is not an end, and a self loop has no orthogonal route
// worth drawing), one that repeats an earlier edge (the two routes would
// sit 14 px apart with their labels on top of each other), a label past
// diagramMaxEdgeLabel runes (the widest label sets the gap between every
// two layers), a weight without flow (it would mean nothing), or a
// negative weight.
func validateDiagramEdges(b Block, ids map[string]string) error {
	seen := map[string]int{}
	for k, e := range b.Edges {
		for _, end := range []string{e.From, e.To} {
			if ids[end] != "node" {
				return fmt.Errorf("edge %d: %q is not a node", k+1, end)
			}
		}
		if e.From == e.To {
			return fmt.Errorf("edge %d: from and to are both %q", k+1, e.From)
		}
		key := e.From + "\x00" + e.To
		if j, dup := seen[key]; dup {
			return fmt.Errorf("edge %d repeats edge %d (%s to %s)", k+1, j, e.From, e.To)
		}
		seen[key] = k + 1
		if runesOver(e.Label, diagramMaxEdgeLabel) {
			return fmt.Errorf(
				"edge %d (%s to %s): label is over %d characters",
				k+1,
				e.From,
				e.To,
				diagramMaxEdgeLabel,
			)
		}
		if e.Weight < 0 {
			return fmt.Errorf(
				"edge %d (%s to %s): weight %v, want 0 or more",
				k+1,
				e.From,
				e.To,
				e.Weight,
			)
		}
		if e.Weight != 0 && !e.Flow {
			return fmt.Errorf("edge %d (%s to %s): weight needs flow", k+1, e.From, e.To)
		}
	}
	return nil
}

// validateDiagramKey refuses a key with more items than there are tones,
// an item without a tone, with an unknown one, or with one an earlier item
// names, and a label that is blank or past diagramMaxKeyLabel runes. The
// ids are not used: a key names tones, not boxes.
func validateDiagramKey(b Block, _ map[string]string) error {
	if len(b.Key) > len(graphTones) {
		return fmt.Errorf("key: %d items, at most %d (one per tone)", len(b.Key), len(graphTones))
	}
	seen := map[string]int{}
	for k, item := range b.Key {
		if item.Tone == "" {
			return fmt.Errorf("key item %d has no tone", k+1)
		}
		if !validTone(item.Tone) {
			return fmt.Errorf(
				"key item %d: unknown tone %q (want one of %s)",
				k+1,
				item.Tone,
				strings.Join(graphTones, ", "),
			)
		}
		if j, dup := seen[item.Tone]; dup {
			return fmt.Errorf("key item %d: tone %q is already item %d's", k+1, item.Tone, j)
		}
		seen[item.Tone] = k + 1
		if strings.TrimSpace(item.Label) == "" {
			return fmt.Errorf("key item %d (%s) has no label", k+1, item.Tone)
		}
		if runesOver(item.Label, diagramMaxKeyLabel) {
			return fmt.Errorf(
				"key item %d (%s): label is over %d characters (put the rest in the caption)",
				k+1,
				item.Tone,
				diagramMaxKeyLabel,
			)
		}
	}
	return nil
}

// validateDiagramSteps refuses a step without a caption, a focus id that
// names nothing or something still hidden at that step, an element step
// without steps or outside 1..len(steps), and an element that would appear
// before what holds it: a group before its parent, a node before its
// group, an edge before either end.
func validateDiagramSteps(b Block, ids map[string]string) error {
	stepOf := map[string]int{}
	for _, g := range b.Groups {
		if err := diagramStepRange(b, "group", g.ID, g.Step); err != nil {
			return err
		}
		stepOf[g.ID] = g.Step
	}
	for _, g := range b.Groups {
		if err := diagramStepAfter("group", g.ID, g.Step, g.Group, stepOf); err != nil {
			return err
		}
	}
	for _, n := range b.Nodes {
		if err := diagramStepRange(b, "node", n.ID, n.Step); err != nil {
			return err
		}
		stepOf[n.ID] = n.Step
		if err := diagramStepAfter("node", n.ID, n.Step, n.Group, stepOf); err != nil {
			return err
		}
	}
	for k, e := range b.Edges {
		name := fmt.Sprintf("edge %d (%s to %s)", k+1, e.From, e.To)
		if err := diagramStepRange(b, "", name, e.Step); err != nil {
			return err
		}
		for _, end := range []string{e.From, e.To} {
			if err := diagramStepAfter("", name, e.Step, end, stepOf); err != nil {
				return err
			}
		}
	}
	for k, st := range b.Steps {
		if strings.TrimSpace(st.Caption) == "" {
			return fmt.Errorf("step %d has no caption", k+1)
		}
		for _, id := range st.Focus {
			if ids[id] == "" {
				return fmt.Errorf("step %d: focus %q names no node or group", k+1, id)
			}
			if stepOf[id] > k+1 {
				return fmt.Errorf(
					"step %d: focus %q is not shown until step %d",
					k+1,
					id,
					stepOf[id],
				)
			}
		}
	}
	return nil
}

// diagramStepRange refuses a step on a diagram without steps or outside
// 1..len(steps); 0 means from the start and always passes.
func diagramStepRange(b Block, what, name string, step int) error {
	if what != "" {
		name = what + " " + strconv.Quote(name)
	}
	switch {
	case step == 0:
		return nil
	case len(b.Steps) == 0:
		return fmt.Errorf("%s names step %d but the diagram has no steps", name, step)
	case step < 1 || step > len(b.Steps):
		return fmt.Errorf("%s step %d: want 1 to %d", name, step, len(b.Steps))
	}
	return nil
}

// diagramStepAfter refuses an element whose step comes before the step of
// the element it depends on (its group, its parent, or an edge's end).
func diagramStepAfter(what, name string, step int, holder string, stepOf map[string]int) error {
	if holder == "" || step >= stepOf[holder] {
		return nil
	}
	if what != "" {
		name = what + " " + strconv.Quote(name)
	}
	at := "from the start"
	if step > 0 {
		at = fmt.Sprintf("at step %d", step)
	}
	return fmt.Errorf("%s appears %s, before %q at step %d", name, at, holder, stepOf[holder])
}

// validateImage refuses an image without alt, which read-aloud reads in the
// image's place, and a src that is neither an http(s) URL nor the served
// path of a stored image.
func validateImage(b Block) error {
	if strings.TrimSpace(b.Alt) == "" {
		return fmt.Errorf(
			"image %q: alt is required (read-aloud reads it in the image's place)",
			b.Src,
		)
	}
	if !ImageSrcAllowed(b.Src) {
		return fmt.Errorf(
			"image %q: src must be an http or https URL or a stored image path %s<sha256 hex>.<png|jpg|gif|webp>",
			b.Src,
			images.Prefix,
		)
	}
	return nil
}

// ImageSrcAllowed reports whether an image block may point at src: an
// absolute http or https URL, or the served path of an image in the local
// store. A file path is neither; the MCP tools turn a file on this machine
// into a stored image before the Doc reaches the renderer.
func ImageSrcAllowed(src string) bool {
	_, stored := images.NameOf(src)
	return stored || IsHTTPURL(src)
}

// IsHTTPURL reports whether s is an absolute http or https URL, the only
// kind of URL a logo or an image may point at.
func IsHTTPURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	return (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// validateChrome refuses a deck chrome field outside its vocabulary, like an
// unknown graph tone: an unknown logo_position or progress value, and a logo
// that is neither "none" nor an http(s) URL.
func validateChrome(d Doc) error {
	if d.LogoPosition != "" && !slices.Contains(logoPositions, d.LogoPosition) {
		return fmt.Errorf(
			"logo_position %q: want one of %s", d.LogoPosition, strings.Join(logoPositions, ", "),
		)
	}
	if d.Progress != "" && !slices.Contains(progressKinds, d.Progress) {
		return fmt.Errorf(
			"progress %q: want one of %s",
			d.Progress,
			strings.Join(progressKinds, ", "),
		)
	}
	if d.Logo != "" && d.Logo != "none" && !IsHTTPURL(d.Logo) {
		return fmt.Errorf(`logo %q: want "none" or an http(s) URL`, d.Logo)
	}
	if d.Transition != "" && !slices.Contains(transitions, d.Transition) {
		return fmt.Errorf(
			"transition %q: want one of %s", d.Transition, strings.Join(transitions, ", "),
		)
	}
	return nil
}

// validateSection refuses a layout outside its vocabulary, a tone that is
// not a palette role, and a split section validateSplit refuses. A tone is
// a role name only: the panel accent's legacy alias is not one, because the
// slide reads the role as var(--<tone>) and an alias would pin the page to
// one family's choice.
func validateSection(s Section) error {
	if s.Layout != "" && !slices.Contains(layouts, s.Layout) {
		return fmt.Errorf(
			"section %q: unknown layout %q (want one of %s)",
			s.Heading, s.Layout, strings.Join(layouts, ", "),
		)
	}
	if s.Tone != "" && !webkit.IsRole(s.Tone) {
		return fmt.Errorf(
			"section %q: unknown tone %q (want one of %s)",
			s.Heading, s.Tone, strings.Join(webkit.Roles(), ", "),
		)
	}
	if s.Layout == splitLayout {
		return validateSplit(s)
	}
	return nil
}

// splitLayout puts a slide's heading and text blocks in a left column and
// its one visual in a right column (MAD-581).
const splitLayout = "split"

// splitVisuals is how many visuals a split slide holds: the one its right
// column shows.
const splitVisuals = 1

// splitVisualKinds are the blocks a split slide's right column takes: the
// ones the deck view sizes as a visual.
var splitVisualKinds = []string{"chart", "diagram", "graph", "image", "terminal"}

// IsSplitVisual reports whether b is a block a split slide shows in its
// right column.
func IsSplitVisual(b Block) bool { return slices.Contains(splitVisualKinds, b.T) }

// validateSplit refuses a split section without exactly splitVisuals visual
// as a top-level block, where the deck view finds it, and one with a
// columns block, since the slide is two columns already. A visual inside a
// details block counts as misplaced, not as the slide's visual.
func validateSplit(s Section) error {
	top := 0
	for _, b := range s.Blocks {
		if b.T == "columns" {
			return fmt.Errorf(
				`section %q: layout "split" is two columns already, so it takes no columns block`,
				s.Heading,
			)
		}
		if k := slices.IndexFunc(b.Blocks, IsSplitVisual); k >= 0 {
			return fmt.Errorf(
				`section %q: layout "split" takes its %s as a top-level block, not inside details`,
				s.Heading, b.Blocks[k].T,
			)
		}
		if IsSplitVisual(b) {
			top++
		}
	}
	if top != splitVisuals {
		return fmt.Errorf(
			`section %q: layout "split" takes exactly %d visual (%s) beside its text, found %d`,
			s.Heading, splitVisuals, strings.Join(splitVisualKinds, ", "), top,
		)
	}
	return nil
}

// validateDoc refuses a Doc the renderer cannot honour: a chrome field or a
// section field outside its vocabulary, a block validateBlocks refuses,
// more than one graph block, since a page has one graph and the page view
// mounts it in the one container the graph block renders, and a terminal
// session ValidateTerminalSessions refuses.
func validateDoc(d Doc) error {
	if err := validateChrome(d); err != nil {
		return err
	}
	graphs := 0
	for _, s := range d.Sections {
		if err := validateSection(s); err != nil {
			return err
		}
		if err := validateBlocks(s.Blocks, 0); err != nil {
			return err
		}
		graphs += countGraphs(s.Blocks)
	}
	if graphs > 1 {
		return fmt.Errorf("graph block: a page places its one graph once, found %d", graphs)
	}
	return ValidateTerminalSessions(d)
}

// TerminalSpec is what serve starts a terminal session from: the command,
// the directory, and the prefill a terminal block gives, trimmed as
// normalizeBlock trims them.
type TerminalSpec struct {
	Cmd     string
	Cwd     string
	Prefill string
}

func (s TerminalSpec) String() string {
	return fmt.Sprintf("(cmd %q, cwd %q, prefill %q)", s.Cmd, s.Cwd, s.Prefill)
}

// terminalSpecOf reads the spec terminal block b gives.
func terminalSpecOf(b Block) TerminalSpec {
	return TerminalSpec{
		Cmd:     strings.TrimSpace(b.Cmd),
		Cwd:     strings.TrimSpace(b.Cwd),
		Prefill: strings.TrimSpace(b.Prefill),
	}
}

// FindTerminalSpec returns the spec of the terminal session that docs name
// session, and false when no terminal block of docs names it. Serve reads a
// session's spec here, from the page it stored, so nothing a browser sends
// chooses what runs. ValidateTerminalSessions holds every block naming one
// session to one spec, so the first block found speaks for all of them.
func FindTerminalSpec(session string, docs ...Doc) (TerminalSpec, bool) {
	errFound := errors.New("render: terminal spec found")
	var spec TerminalSpec
	for i := range docs {
		err := docs[i].EachBlock(func(b *Block) error {
			if isTerminal(*b) && b.Session == session {
				spec = terminalSpecOf(*b)
				return errFound
			}
			return nil
		})
		if err != nil { // errFound is the only error the walk returns
			return spec, true
		}
	}
	return TerminalSpec{}, false
}

// ValidateTerminalSessions refuses a terminal session that two blocks of
// docs name with a different cmd, cwd, or prefill. Serve starts a session
// once per page, from one of each, so the other block's would be dropped
// without a word. Rows may differ: it is only the height a block shows. validateDoc
// runs it on one Doc; the MCP tools run it on a page's brief and deck
// together, since both renditions attach to the page's sessions.
func ValidateTerminalSessions(docs ...Doc) error {
	seen := map[string]TerminalSpec{}
	for i := range docs {
		err := docs[i].EachBlock(func(b *Block) error {
			if !isTerminal(*b) {
				return nil
			}
			spec := terminalSpecOf(*b)
			first, ok := seen[b.Session]
			if !ok {
				seen[b.Session] = spec
				return nil
			}
			if spec != first {
				return fmt.Errorf(
					"terminal %q: blocks naming the session give %s and %s; it starts once, from one cmd, cwd, and prefill",
					b.Session,
					first,
					spec,
				)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// chromeSpec marshals the deck chrome fields to the JSON island the deck
// view reads, under the same script-context rules as chartSpec. Empty when
// no field is set, so the template emits no island.
func chromeSpec(d Doc) template.JS {
	if !d.hasChrome() {
		return ""
	}
	spec := struct {
		Logo         string `json:"logo,omitempty"`
		LogoPosition string `json:"logo_position,omitempty"`
		Progress     string `json:"progress,omitempty"`
		Presenter    string `json:"presenter,omitempty"`
		Footer       string `json:"footer,omitempty"`
		Transition   string `json:"transition,omitempty"`
	}{d.Logo, d.LogoPosition, d.Progress, d.Presenter, d.Footer, d.chromeTransition()}
	out, err := json.Marshal(spec)
	if err != nil {
		return "{}"
	}
	return template.JS(out)
}

// RenderDoc converts a Doc to the brief's HTML body fragment. The deck
// chrome fields are validated but emit nothing: the brief ignores them.
func RenderDoc(d Doc, title string) (string, error) {
	return renderDoc(d, title, false)
}

// RenderDeck converts a Doc to the deck's HTML body fragment: the brief's
// markup plus the chrome island at its head and the presenter byline under
// the meta line, each only when the Doc sets the field.
func RenderDeck(d Doc, title string) (string, error) {
	return renderDoc(d, title, true)
}

func renderDoc(d Doc, title string, deck bool) (string, error) {
	if err := validateDoc(d); err != nil {
		return "", fmt.Errorf("render doc: %w", err)
	}
	d.normalize()
	title = normalizeNames(title)

	type docWithTitle struct {
		Doc
		Title  string
		Deck   bool
		Chrome template.JS
	}
	data := docWithTitle{Doc: d, Title: title, Deck: deck}
	if deck {
		data.Chrome = chromeSpec(d)
	}
	var buf bytes.Buffer
	if err := docTemplate.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("render doc: %w", err)
	}
	return buf.String(), nil
}
