package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mad01/thismoon/kit/agentdoc"
	"github.com/mad01/thismoon/kit/doctor"
	"github.com/mad01/thismoon/kit/notify"
	present "github.com/mad01/thismoon/services/present"
	"github.com/mad01/thismoon/services/present/internal/author"
	"github.com/mad01/thismoon/services/present/internal/baseurl"
	"github.com/mad01/thismoon/services/present/internal/images"
	"github.com/mad01/thismoon/services/present/internal/lint"
	"github.com/mad01/thismoon/services/present/internal/render"
	"github.com/mad01/thismoon/services/present/internal/sharedclient"
	"github.com/mad01/thismoon/services/present/internal/store"
)

// openURL launches the system browser for url. Factored as a package var so
// tests can substitute it without spawning a real process.
var openURL = func(url string) error {
	return exec.Command("/usr/bin/open", url).Start()
}

// hint points an error's reader at present's self-diagnosis surface. Tool
// errors pick it up in withHint; server.go calls it directly for the one
// error that never flows through a handler.
func hint(err error) error {
	return agentdoc.Hint(err, present.Facts())
}

// withHint wraps a tool handler so any error it returns carries the hint,
// applied exactly once here at registration instead of at every return site
// inside the handlers. hint is nil-safe, so a clean return passes through.
func withHint[In, Out any](
	h func(context.Context, *mcp.CallToolRequest, In) (*mcp.CallToolResult, Out, error),
) func(context.Context, *mcp.CallToolRequest, In) (*mcp.CallToolResult, Out, error) {
	return func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		res, out, err := h(ctx, req, in)
		return res, out, hint(err)
	}
}

// handlers carries the dependencies shared by all present tools. baseURL is
// the fixed URL prefix locally and the display override on a shared
// instance, where an empty value means derive from the request. images is
// where an image block's local file lands; nil on a shared instance, which
// takes image URLs only.
type handlers struct {
	store   store.Store
	mode    Mode
	baseURL string
	now     func() time.Time
	open    func(url string) error
	checks  func(ctx context.Context) []doctor.Check
	sharer  *sharedclient.Client
	images  *images.Store
	// workdir is the local page store's directory, where present_export
	// reads the asset cache and writes its file; empty on a shared instance.
	workdir string
}

// createAnnotations is shared by both create tools.
var createAnnotations = &mcp.ToolAnnotations{
	DestructiveHint: new(false),
	IdempotentHint:  false,
	OpenWorldHint:   new(false),
}

// skillPointer names the guide the create and update descriptions end on.
// The descriptions carry the shape of the input; the skill carries the
// rules, so a rule changes in one place.
const skillPointer = "The present skill (skills/present/SKILL.md in the thismoon repo) is the guide: which block answers which question, the page types and their skeletons, the chart kind picker and its limits, the colour rules for graphs and diagrams, the deck rules, and worked examples. Load it before writing a page."

// warningsDescription is the part of the create and update descriptions
// that says what the warnings in the result are and what to do with them.
const warningsDescription = "The result lists `warnings` when the page passes a house limit, each with its rule, where, and a message that gives the reason and the fix; `more` counts the ones not listed. " +
	"A warning never refuses the page: fix what applies in one present_update and leave the rest. `present limits` prints every rule. "

// deckDescription is the part of the create and update descriptions that
// teaches a client what a deck is; the two tools share it so they cannot
// drift apart. The deck rules live in present_create's deck parameter.
const deckDescription = "A page can also carry a slide deck beside its content, or instead of it: pass a second Doc JSON object as `deck`. " +
	"Each section is one slide, the deck's summary, meta, and chips make the title slide, and references make the last. " +
	"The deck is authored on its own and says less than the content; present_create's `deck` parameter lists its chrome and per-slide fields and the rules that keep a deck a deck. " +
	"The deck is served at the returned deck_url, and present_source returns its Doc for editing. "

func registerTools(s *mcp.Server, h *handlers) {
	if h.mode == ModeShared {
		mcp.AddTool(s, &mcp.Tool{
			Name: "present_create",
			Description: "Create a page on this shared instance and return its id and URL. " +
				"Provide a Doc JSON object as `content`; the server renders it to HTML with the correct CSS classes and structure. " +
				"Pass an optional Graph JSON object as `graph` (structured nodes/edges) and optional `references` (source links displayed at the bottom). " +
				deckDescription + "At least one of `content` and `deck` is required. " +
				"Set `ephemeral` to have the page expire 30 days after its last update; otherwise it stays until deleted. " +
				"The author key this connection sends as its bearer token becomes the page's author; only it can update the page. " +
				"Keep the returned URL: nothing on this instance lists pages. " +
				warningsDescription + skillPointer,
			Annotations: createAnnotations,
		}, withHint(h.handleCreateShared))
	} else {
		mcp.AddTool(s, &mcp.Tool{
			Name: "present_create",
			Description: "Create a new presentation page and return its id and URL. " +
				"Provide a Doc JSON object as `content`; the server renders it to HTML with the correct CSS classes and structure. " +
				"Pass an optional Graph JSON object as `graph` (structured nodes/edges) and optional `references` (source links displayed at the bottom). " +
				deckDescription + "At least one of `content` and `deck` is required. " +
				"Keep the returned id; it is the handle for present_update/present_read/present_open. " +
				warningsDescription + skillPointer,
			Annotations: createAnnotations,
		}, withHint(h.handleCreate))
	}

	mcp.AddTool(s, &mcp.Tool{
		Name: "present_read",
		Description: "Read a presentation's current title, rendered HTML content, rendered deck HTML, graph JS, version, and URLs by id. " +
			"For editing, prefer present_source: it returns the structured source in the format present_update accepts.",
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:  true,
			OpenWorldHint: new(false),
		},
	}, withHint(h.handleRead))

	mcp.AddTool(s, &mcp.Tool{
		Name: "present_source",
		Description: "Get a presentation's editable source by id: the Doc JSON it was created from (content_format=doc), the structured graph JSON (graph_format=json), the deck's Doc JSON (`deck`, empty when the page has no deck), plus references. " +
			"All come back in exactly the format present_update accepts, so you can modify them and pass them straight back. Use this to mutate a page from a new or restored session. " +
			"Legacy pages return content_format=html (raw HTML) or graph_format=js (raw JS); those can only be edited in that form. " +
			"Pass `version` for an earlier version the page still keeps (a local page keeps its newest 20); passing that source back to present_update restores it as a new version.",
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:  true,
			OpenWorldHint: new(false),
		},
	}, withHint(h.handleSource))

	mcp.AddTool(s, &mcp.Tool{
		Name: "present_update",
		Description: "Update an existing presentation. The `id` parameter is REQUIRED: it is the page id returned by present_create. " +
			"Provide a Doc JSON object as `content`, a Graph JSON object as `graph`, and/or a Doc JSON object as `deck`. " +
			deckDescription +
			"Only the fields you provide are changed (omit a field to leave it as-is); pass an empty string to clear the graph or to remove the deck. " +
			"A page always keeps at least one of content and deck: an update that would remove the last one is refused. " +
			"Bumps the page version so any open browser tab auto-reloads, so you don't need to call present_open again after an update. " +
			warningsDescription + skillPointer,
		Annotations: &mcp.ToolAnnotations{
			DestructiveHint: new(true),
			IdempotentHint:  false,
			OpenWorldHint:   new(false),
		},
	}, withHint(h.handleUpdate))
	registerSectionTool(s, h)
	registerExportTool(s, h)

	// A shared instance lists nothing (pages are reachable by id alone,
	// docs/adr/0018) and has no browser to open.
	if h.mode == ModeLocal {
		mcp.AddTool(s, &mcp.Tool{
			Name:        "present_list",
			Description: "List all presentations (id, title, URL, version, last updated), newest first.",
			Annotations: &mcp.ToolAnnotations{
				ReadOnlyHint:  true,
				OpenWorldHint: new(false),
			},
		}, withHint(h.handleList))

		mcp.AddTool(s, &mcp.Tool{
			Name: "present_open",
			Description: "Open a presentation in the default browser (macOS `open`). " +
				"Set `deck` to open the page's slide deck instead of its content. " +
				"Call this AT MOST ONCE per presentation: after the tab is open, present_update triggers an automatic reload, " +
				"so don't call present_open again for subsequent edits. " +
				"If this fails (sandbox or PATH issue), return the URL from present_create to the user instead.",
			Annotations: &mcp.ToolAnnotations{
				DestructiveHint: new(false),
				IdempotentHint:  false,
				OpenWorldHint:   new(false),
			},
		}, withHint(h.handleOpen))

		// Remote control needs a store that relays commands to open tabs;
		// only the filesystem store does, and only local mode runs on it
		// unwrapped.
		if _, ok := h.deckController(); ok {
			mcp.AddTool(s, &mcp.Tool{
				Name: "present_deck",
				Description: "Drive the slide deck of a page that is open in the browser: `start` and `stop` presenting " +
					"(the chrome hides and one slide fills the window; browser fullscreen needs a click, the F key, or the Present button), " +
					"`next`, `prev`, or `goto` a 1-based `slide`. On a slide with `reveal` or a chart or diagram with `steps`, `next` and `prev` walk the items and the block's steps the way the keys do, and `goto` lands with every step shown. Every open tab of the deck follows within a second. " +
					"The reader can also use the keyboard: Right, Space, or PageDown for the next slide, Left or PageUp for the previous, " +
					"Home and End for the first and last, N for the speaker notes drawer, F or P to start presenting (pressed while presenting they go fullscreen again after a reload, and in fullscreen they stop), Esc to stop. " +
					"Open the deck first with present_open(deck: true) or its deck_url.",
				Annotations: &mcp.ToolAnnotations{
					DestructiveHint: new(false),
					IdempotentHint:  false,
					OpenWorldHint:   new(false),
				},
			}, withHint(h.handleDeck))
		}

		if h.sharer != nil {
			mcp.AddTool(s, &mcp.Tool{
				Name: "present_share",
				Description: "Push a local page to the configured shared instance and return the link others can open. " +
					"Sharing again replaces the copy under the same link. Set `ephemeral` to have the copy expire 30 days after " +
					"the last share; otherwise it stays until `present unshare`. Only this machine's author key can change the copy. " +
					"A `warnings` entry with rule `render-level` means the shared instance's client code is older than this " +
					"present's, so the copy may draw wrong there: pass it on to the user, who updates the instance and shares again.",
				Annotations: &mcp.ToolAnnotations{
					DestructiveHint: new(false),
					IdempotentHint:  true,
					OpenWorldHint:   new(true),
				},
			}, withHint(h.handleShare))
		}
	}

	// Not wrapped in withHint: the hint says to run `present doctor`, which is
	// exactly what this tool already did.
	mcp.AddTool(s, &mcp.Tool{
		Name: "present_doctor",
		Description: "Diagnose present itself: is the page store readable, is serve reachable, is the running " +
			"build the installed one. Returns one result per check with `ok` false if any failed. " +
			"Read-only: it probes, it changes nothing. " +
			"The store check matters most: these tools write the page store directly, so pages can be created " +
			"and updated with serve down; only the URLs stop resolving. " +
			"Call this when a present tool errors or a page URL doesn't load.",
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:  true,
			OpenWorldHint: new(false),
		},
	}, h.handleDoctor)
}

// header returns the HTTP headers behind a tool call, which the streamable
// HTTP transport attaches to every request. Nil over stdio and in tests
// that pass no request.
func header(req *mcp.CallToolRequest) http.Header {
	if req == nil || req.Extra == nil {
		return nil
	}
	return req.Extra.Header
}

// url is the public URL of a page for the caller: the fixed prefix locally,
// the origin the request arrived on (or the override) on a shared instance.
func (h *handlers) url(req *mcp.CallToolRequest, id string) string {
	base := h.baseURL
	if h.mode == ModeShared {
		if derived := baseurl.FromHeader(header(req), h.baseURL); derived != "" {
			base = derived
		}
	}
	return base + "/p/" + id
}

// deckURL is the public URL of a page's slide deck: the page URL with the
// deck view's suffix.
func deckURL(pageURL string) string {
	return pageURL + "/deck"
}

// deckController returns the store's remote-control surface when it has
// one. The filesystem store does; a wrapped or cluster store does not, and
// then neither present_deck nor its handler exist.
func (h *handlers) deckController() (store.DeckController, bool) {
	dc, ok := h.store.(store.DeckController)
	return dc, ok
}

// renewing wraps a write's edit so that on a shared instance an ephemeral
// page's 30 days start over, as on every write there. Locally it returns fn
// as it is.
func (h *handlers) renewing(fn store.EditFunc) store.EditFunc {
	if h.mode != ModeShared {
		return fn
	}
	return store.RenewEphemeral(fn, h.expiry(true))
}

// expiry returns when an ephemeral page touched now expires, or nil.
func (h *handlers) expiry(ephemeral bool) *time.Time {
	if !ephemeral {
		return nil
	}
	t := h.now().UTC().Add(present.SharedTTL)
	return &t
}

// resolveContent detects whether s is a Doc JSON object or a legacy HTML
// string and compiles it. The result holds the rendered HTML either way.
// For a Doc it also holds the canonical Doc JSON (re-marshaled from the
// parsed struct), which the caller persists for future re-renders, and the
// Doc itself; for HTML input JSON is nil and the Doc empty.
func resolveContent(s string, title string) (render.Compiled, error) {
	s = strings.TrimSpace(s)
	if len(s) == 0 {
		return render.Compiled{}, nil
	}
	if s[0] == '{' {
		return render.Compile([]byte(s), title)
	}
	return render.Compiled{HTML: s}, nil
}

// resolveDeck compiles a deck's Doc JSON to the HTML fragment deck.html holds
// and returns it with the canonical Doc JSON deck.json holds and the Doc.
// Unlike content, a deck has no legacy form: anything but a Doc object is
// refused.
func resolveDeck(s string, title string) (render.Compiled, error) {
	s = strings.TrimSpace(s)
	if len(s) == 0 {
		return render.Compiled{}, nil
	}
	if s[0] != '{' {
		return render.Compiled{}, errors.New(
			"deck: want Doc JSON (an object with sections, one per slide)",
		)
	}
	c, err := render.CompileDeck([]byte(s), title)
	if err != nil {
		return render.Compiled{}, fmt.Errorf("deck: %w", err)
	}
	return c, nil
}

// checkRenditions refuses a brief and a deck that name one terminal session
// with a different cmd or cwd: both attach to the page's sessions, and serve
// starts each once. Each Doc was checked on its own when it compiled.
func checkRenditions(content, deck render.Doc) error {
	if err := render.ValidateTerminalSessions(content, deck); err != nil {
		return fmt.Errorf("content and deck: %w", err)
	}
	return nil
}

// resolveGraph detects whether s is a GraphInput JSON object or a legacy JS
// string and returns a JS script string either way. When the input is a
// structured graph, it also returns the canonical GraphInput JSON (re-marshaled
// from the parsed struct) so the caller can persist it for future re-renders;
// srcJSON is nil for legacy JS input.
func resolveGraph(s string) (js string, srcJSON []byte, err error) {
	s = strings.TrimSpace(s)
	if len(s) == 0 {
		return "", nil, nil
	}
	if s[0] == '{' {
		return parseGraphAndRender([]byte(s))
	}
	return s, nil, nil
}

// parseGraphAndRender decodes GraphInput JSON and compiles it the way every
// graph write path does, so the MCP tools and the markdown import share one
// implementation.
func parseGraphAndRender(data []byte) (js string, srcJSON []byte, err error) {
	var g render.GraphInput
	if err := json.Unmarshal(data, &g); err != nil {
		return "", nil, fmt.Errorf("parse graph: %w", err)
	}
	return render.CompileGraph(g)
}

// ── create ──

type refInput struct {
	Title string `json:"title" jsonschema:"display label for the link"`
	URL   string `json:"url"   jsonschema:"full URL (https://...) pointing at repos, docs, PRs, or any external material cited in the brief"`
}

type createInput struct {
	Title      string     `json:"title"                jsonschema:"presentation title (shown in the browser tab and page header)"`
	Content    string     `json:"content,omitempty"    jsonschema:"Page content (the brief) as a Doc JSON string, or a legacy HTML string. Omit it for a deck-only page (then deck is required).\nDoc: {summary?, meta?, chips?:[{text, style: stat|a|b|c|outline}], sections:[{h, blocks:[{t, ...}], tone?, layout?, notes?, reveal?}]}. Text fields take inline markdown: **bold**, *italic*, backtick-code, [text](url), @chip(style:text).\nBlocks by t: p {text}; h3 {text}; callout {text, sev?: info|warn|ok|error}; table {cols, rows}; kv {kv:[{k,v}]}; list {items, ordered?}; panel {title, sub?, accent?: a palette role}; progress {pct, label?, note?}; graph {} (places the page's one graph, at most once, in a column but never in details); chart {kind: bar|line|area|sparkline|stacked-bar|horizontal-bar|doughnut|scatter|sankey|ribbon, title?, unit?, xunit?, series:[{name?, color?, step?, points:[{x,y}]}] for every kind but sankey, flows:[{from,to,value}] for sankey, steps?:[{caption}] (one step per Next on a deck slide; a series with step k joins at step k; a ribbon steps by period), order?: rank|given (ribbon only), frame?: true keeps a card (brief only)}; diagram {nodes:[{id, label, text?, kind?, tone?, group?, step?}] with node kind: service|store|queue|person|external and tone: neutral|green|red|blue|amber|purple, groups?:[{id, label, tone?, group?, step?}] (a group may sit in one other group), edges?:[{from, to, label?, flow?, weight?, step?}] between two nodes, direction: LR|TB, key?:[{tone, label}] (one swatch per tone the boxes carry, drawn under the diagram beside what that tone means, no tone twice), caption?, steps?:[{caption, focus?:[ids]}]}; code {text, lang?} (verbatim, no inline markdown); html {text}; columns {cols: 2 or 3 arrays of blocks}; stat {value, label, sub?}; quote {text, cite?}; details {summary, blocks}; image {src, alt, caption?, frame?: false drops the border}; terminal {session, cmd?, cwd?, prefill?, rows?} (attaches a live terminal to a terminal session present serve owns, so every block naming the session shows the same process, and is the one card a deck slide may keep; session is 1 to 32 of a-z, 0-9, and -, cmd runs in place of a login shell, cwd is an absolute or ~ path and defaults to the home directory, prefill is typed into the session on start, not run, rows 8 to 60; never in details; a shared instance runs no sessions and shows a placeholder in its place; e.g. {t: terminal, session: demo, cmd: claude, cwd: ~/code/shop, prefill: fix the flaky checkout test} on one slide and the same block on a later slide, so the room sees what Claude did meanwhile).\nSection fields beside h and blocks: tone (a palette role: a band in the brief, the heading rule and accent bar on a slide), and deck-only layout (default|center|statement|section|split), notes (speaker notes), reveal (bool).\nLimits the renderer enforces: columns and details hold any block but columns and details; a ribbon takes at most 4 named series; a diagram at most 24 nodes and 12 groups, groups nested at most 2 levels deep, no element stepped before what holds it; an image src is an http(s) URL or, on a local instance, an absolute or ~ path to a png, jpeg, gif, or webp file of at most 2 MiB (copied into the page store and rewritten to the /img/<hash>.<ext> path present_source returns; a shared instance takes URLs only), and alt is required. A refused Doc names the block and the rule.\nThe present skill says which block answers which question and holds the chart kind picker; load it before writing a page."`
	Deck       string     `json:"deck,omitempty"       jsonschema:"Optional slide deck as a Doc JSON string with the same shape and blocks as content: every section is one slide, summary, meta, and chips fill the title slide, references make the last slide. Authored on its own, never converted from content.\nDeck-level chrome beside summary, meta, and chips, all optional: logo (absent = the embedded repo logo; none hides it; an http(s) URL replaces it), logo_position (bottom-right|bottom-left|top-left|top-right), progress (dots|bar|none; dots give way to a bar above 24 slides), presenter (a byline under the meta line and in the footer), footer (absent = the deck title; none suppresses it; the footer line shows only when presenter or footer is set), transition (fade|slide|none).\nPer section: layout (default|center|statement|section|split; split puts the heading and at most 15 words in a left column and exactly one top-level chart, diagram, graph, image, or terminal in the right one, with no columns block), tone (a palette role for the heading rule and accent bar; a slide never paints a filled box), notes (speaker notes shown in a drawer on the N key, never on the slide), reveal (true: list items and top-level blocks appear one per Next; a chart or diagram with steps walks them right after it appears). A lone stat or quote on a slide is the big-number or quote slide.\nThe rules that keep a deck a deck: the heading is the claim, 3 to 5 short items or two sentences per slide, one highlight per slide, one visual (a chart, a diagram, the graph, an image, a terminal, or a lone stat or quote) per slide, alone or beside one short paragraph in columns, 5 to 12 slides, no filled boxes on a slide (no panel, details, code, or frame: true; a terminal block is the one card a slide may keep, since the live terminal is the point of its slide), detail stays in content. The present skill has the full list, a building-a-deck recipe, and worked examples, among them live-terminal-demo.json: a shell and Claude started on two slides with a prefill each, three talk slides, then both sessions shown again.\nServed at deck_url; the page's graph is shared with the content."`
	Graph      string     `json:"graph,omitempty"      jsonschema:"Optional Cytoscape graph as a structured JSON string {nodes:[{id,label,type?,color?,tone?}], edges:[{from,to,type?,label?,weight?,flow?}], layout?, direction?} or a legacy JS string. One per page, shared by the content and the deck, placed by a graph block.\nNode types: center, module (color: 0 to 3 picks one of four border slots), leaf (the default), registry. Node tones (box background, border, and text as one family, theme-aware): neutral, green, red, blue, amber, purple. Tone every node or none, two or three tones with fixed meanings; use module slots or tones on a graph, never both.\nEdge types: consumes (solid), publishes (dashed). Edge weight (a number, e.g. requests per second) drives line width and tints the busiest edges; flow: true animates dashes from source to target.\nLayouts: dagre (default, layered, for trees and hierarchies), elk (ELK layered with wrapping; folds a long chain into rows to fit the container, for pipelines), elk-layered | elk-mrtree | elk-stress | elk-radial | elk-force (plain layered, tree, stress, radial, force; no folding), cose (no hierarchy, no vendored library needed). Direction (dagre and the ELK engines): TB or LR; omit for auto (LR when the graph has few nodes). The present skill has the engine picker and the colour rules."`
	References []refInput `json:"references,omitempty" jsonschema:"source links shown in a References section at the bottom of the page: repos, docs, PRs consulted while writing the brief"`
}

// errNoRendition is the create-time refusal of a page with nothing to show.
var errNoRendition = errors.New("content or deck is required")

// errLastRendition is the update-time refusal of a patch that would leave
// the page with nothing to show.
var errLastRendition = errors.New("update would leave the page with neither content nor deck")

// sharedCreateInput is createInput plus the one choice a shared page adds.
type sharedCreateInput struct {
	createInput
	Ephemeral bool `json:"ephemeral,omitempty" jsonschema:"expire the page 30 days after its last update instead of keeping it until deleted"`
}

type pageOutput struct {
	ID        string         `json:"id"`
	URL       string         `json:"url"                  jsonschema:"where the page opens: its content, or its deck when the page has no content"`
	HasDeck   bool           `json:"has_deck"`
	DeckURL   string         `json:"deck_url,omitempty"   jsonschema:"where the slide deck opens; set when the page has one"`
	Version   int            `json:"version"`
	Ephemeral bool           `json:"ephemeral,omitempty"`
	ExpiresAt string         `json:"expires_at,omitempty"`
	Warnings  []lint.Finding `json:"warnings,omitempty"   jsonschema:"what the page lint found, by rule, then from the top of the page; the page is stored either way"`
	More      int            `json:"more,omitempty"       jsonschema:"how many more warnings the lint found than are listed"`
}

// pageOutputFor describes p at pageURL. A page without content opens on its
// deck, so its URL is the deck's.
func pageOutputFor(p store.Page, pageURL string) pageOutput {
	out := pageOutput{
		ID: p.ID, URL: pageURL, HasDeck: p.HasDeck, Version: p.Version, Ephemeral: p.Ephemeral,
	}
	if p.HasDeck {
		out.DeckURL = deckURL(pageURL)
		if !p.HasBrief {
			out.URL = out.DeckURL
		}
	}
	if p.ExpiresAt != nil {
		out.ExpiresAt = p.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return out
}

func (h *handlers) handleCreate(
	ctx context.Context,
	req *mcp.CallToolRequest,
	in createInput,
) (*mcp.CallToolResult, pageOutput, error) {
	return h.create(ctx, req, in, false)
}

func (h *handlers) handleCreateShared(
	ctx context.Context,
	req *mcp.CallToolRequest,
	in sharedCreateInput,
) (*mcp.CallToolResult, pageOutput, error) {
	return h.create(ctx, req, in.createInput, in.Ephemeral)
}

// create renders the input and stores the page. On a shared instance the
// caller's key must be present: it becomes the page's author, and the id
// is a fresh capability id.
func (h *handlers) create(
	ctx context.Context,
	req *mcp.CallToolRequest,
	in createInput,
	ephemeral bool,
) (*mcp.CallToolResult, pageOutput, error) {
	if strings.TrimSpace(in.Content) == "" && strings.TrimSpace(in.Deck) == "" {
		return nil, pageOutput{}, errNoRendition
	}
	// Image files named by the Docs become stored images first, so the
	// Docs compile against the paths the page will keep; the files are
	// written only once both Docs compiled.
	ing := h.newImageIngest()
	contentSrc, err := ing.doc(in.Content)
	if err != nil {
		return nil, pageOutput{}, fmt.Errorf("content: %w", err)
	}
	deckSrc, err := ing.doc(in.Deck)
	if err != nil {
		return nil, pageOutput{}, fmt.Errorf("deck: %w", err)
	}
	content, err := resolveContent(contentSrc, in.Title)
	if err != nil {
		return nil, pageOutput{}, fmt.Errorf("content: %w", err)
	}
	deck, err := resolveDeck(deckSrc, in.Title)
	if err != nil {
		return nil, pageOutput{}, err
	}
	if err := checkRenditions(content.Doc, deck.Doc); err != nil {
		return nil, pageOutput{}, err
	}
	graph, graphJSON, err := resolveGraph(in.Graph)
	if err != nil {
		return nil, pageOutput{}, fmt.Errorf("graph: %w", err)
	}
	if err := ing.commit(); err != nil {
		return nil, pageOutput{}, err
	}
	// The structured sources ride along (nil for legacy HTML/JS input) so a
	// future renderer/template change can re-render the page from source and
	// present_source can hand the source back for edits.
	d := store.Draft{
		Title:       in.Title,
		Content:     content.HTML,
		Deck:        deck.HTML,
		Graph:       graph,
		References:  toStoreRefs(in.References),
		Doc:         content.JSON,
		DeckSource:  deck.JSON,
		GraphSource: graphJSON,
	}
	if h.mode == ModeShared {
		hash, ok := author.FromHeader(header(req))
		if !ok {
			return nil, pageOutput{}, author.ErrMissing
		}
		d.ID = store.NewSharedID()
		d.Author = hash
		d.Ephemeral = ephemeral
		d.ExpiresAt = h.expiry(ephemeral)
	}
	p, err := h.store.Create(ctx, d)
	if err != nil {
		return nil, pageOutput{}, err
	}
	notify.Emit(notify.Event{
		Source: "present", Level: "info", Kind: "present.page.created",
		Title: "page created: " + p.Title,
		Tags:  map[string]string{"id": p.ID, "title": p.Title},
	})
	out := pageOutputFor(p, h.url(req, p.ID))
	out.Warnings, out.More = pageWarnings(lint.Check(lint.Page{
		Title: in.Title, Brief: content.Doc, Deck: deck.Doc,
	}))
	return nil, out, nil
}

func toStoreRefs(in []refInput) []store.Reference {
	if len(in) == 0 {
		return nil
	}
	out := make([]store.Reference, len(in))
	for i, r := range in {
		out[i] = store.Reference{Title: r.Title, URL: r.URL}
	}
	return out
}

func fromStoreRefs(in []store.Reference) []refInput {
	if len(in) == 0 {
		return nil
	}
	out := make([]refInput, len(in))
	for i, r := range in {
		out[i] = refInput{Title: r.Title, URL: r.URL}
	}
	return out
}

// ── read ──

type readInput struct {
	ID string `json:"id" jsonschema:"page id returned by present_create"`
}

type readOutput struct {
	ID         string     `json:"id"`
	Title      string     `json:"title"`
	Content    string     `json:"content"`
	Deck       string     `json:"deck"                 jsonschema:"rendered HTML of the slide deck; empty when the page has none"`
	HasDeck    bool       `json:"has_deck"`
	Graph      string     `json:"graph"`
	References []refInput `json:"references,omitempty"`
	Version    int        `json:"version"`
	URL        string     `json:"url"`
	DeckURL    string     `json:"deck_url,omitempty"`
	UpdatedAt  string     `json:"updated_at"`
}

func (h *handlers) handleRead(
	ctx context.Context,
	req *mcp.CallToolRequest,
	in readInput,
) (*mcp.CallToolResult, readOutput, error) {
	p, err := h.store.Get(ctx, in.ID)
	if err != nil {
		return nil, readOutput{}, err
	}
	urls := pageOutputFor(p, h.url(req, p.ID))
	return nil, readOutput{
		ID: p.ID, Title: p.Title, Content: p.Content, Deck: p.Deck, HasDeck: p.HasDeck, Graph: p.Graph,
		References: fromStoreRefs(p.References),
		Version:    p.Version, URL: urls.URL, DeckURL: urls.DeckURL,
		UpdatedAt: p.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z"),
	}, nil
}

// ── source ──

type sourceInput struct {
	ID      string `json:"id"                jsonschema:"page id returned by present_create"`
	Version int    `json:"version,omitempty" jsonschema:"an earlier version to return instead of the current one; a local page keeps its newest 20"`
}

type sourceOutput struct {
	ID            string     `json:"id"`
	Title         string     `json:"title"`
	ContentFormat string     `json:"content_format"         jsonschema:"doc = structured Doc JSON (editable, pass back to present_update); html = legacy raw HTML (no Doc source persisted)"`
	Content       string     `json:"content"`
	Deck          string     `json:"deck,omitempty"         jsonschema:"the slide deck's Doc JSON (editable, pass back to present_update as deck); empty when the page has no deck"`
	GraphFormat   string     `json:"graph_format,omitempty" jsonschema:"json = structured GraphInput JSON (editable); js = legacy raw JS; empty = page has no graph"`
	Graph         string     `json:"graph,omitempty"`
	References    []refInput `json:"references,omitempty"`
	Version       int        `json:"version"`
	URL           string     `json:"url"`
	DeckURL       string     `json:"deck_url,omitempty"`
}

func (h *handlers) handleSource(
	ctx context.Context,
	req *mcp.CallToolRequest,
	in sourceInput,
) (*mcp.CallToolResult, sourceOutput, error) {
	p, err := h.store.Get(ctx, in.ID)
	if err != nil {
		return nil, sourceOutput{}, err
	}
	urls := pageOutputFor(p, h.url(req, p.ID))
	if in.Version > 0 && in.Version != p.Version {
		out, err := h.sourceAt(ctx, in.ID, in.Version)
		out.URL, out.DeckURL = urls.URL, urls.DeckURL
		return nil, out, err
	}
	out := sourceOutput{
		ID: p.ID, Title: p.Title,
		References: fromStoreRefs(p.References),
		Version:    p.Version, URL: urls.URL, DeckURL: urls.DeckURL,
	}
	doc, err := h.store.LoadDoc(ctx, in.ID)
	switch {
	case err == nil:
		out.ContentFormat, out.Content = "doc", string(doc)
	case errors.Is(err, store.ErrNotFound):
		out.ContentFormat, out.Content = "html", p.Content
	default:
		return nil, sourceOutput{}, err
	}
	if p.HasDeck {
		// A deck always comes from a Doc, so a missing source is a page
		// written by something other than these tools; hand back nothing
		// rather than the rendered HTML, which present_update would refuse.
		src, err := h.store.LoadDeckSource(ctx, in.ID)
		switch {
		case err == nil:
			out.Deck = string(src)
		case errors.Is(err, store.ErrNotFound):
		default:
			return nil, sourceOutput{}, err
		}
	}
	if p.HasGraph {
		src, err := h.store.LoadGraphSource(ctx, in.ID)
		switch {
		case err == nil:
			out.GraphFormat, out.Graph = "json", string(src)
		case errors.Is(err, store.ErrNotFound):
			out.GraphFormat, out.Graph = "js", p.Graph
		default:
			return nil, sourceOutput{}, err
		}
	}
	return nil, out, nil
}

// errNoHistory is present_source asked for an earlier version on a store
// that keeps none: a shared instance.
var errNoHistory = errors.New(
	"this instance keeps no page history; omit version for the current source",
)

// sourceAt is present_source for a kept earlier version, from the page's
// history.
func (h *handlers) sourceAt(ctx context.Context, id string, version int) (sourceOutput, error) {
	hist, ok := h.store.(store.Historian)
	if !ok {
		return sourceOutput{}, errNoHistory
	}
	rev, err := hist.Revision(ctx, id, version)
	if err != nil {
		return sourceOutput{}, err
	}
	out := sourceOutput{
		ID: id, Title: rev.Title, Deck: rev.DeckSource,
		References: fromStoreRefs(rev.References), Version: rev.Version,
	}
	out.ContentFormat, out.Content = rev.ContentSource()
	out.GraphFormat, out.Graph = rev.GraphSourceOf()
	return out, nil
}

// ── update ──

type updateInput struct {
	ID         string      `json:"id"                   jsonschema:"page id to update"`
	Title      *string     `json:"title,omitempty"      jsonschema:"new title; omit to leave unchanged"`
	Content    *string     `json:"content,omitempty"    jsonschema:"new page content as a Doc JSON string or legacy HTML string; omit to leave unchanged"`
	Deck       *string     `json:"deck,omitempty"       jsonschema:"new slide deck as a Doc JSON string, with the same shape, chrome fields, per-slide fields, and rules as present_create's deck; omit to leave unchanged, empty string to remove the deck"`
	Graph      *string     `json:"graph,omitempty"      jsonschema:"new graph as structured JSON string or legacy JS string; omit to leave unchanged, empty string to remove"`
	References *[]refInput `json:"references,omitempty" jsonschema:"replace the references list; omit to leave unchanged, empty array to clear"`
}

// sourcePlan is what an update does to the page's sources. A source the
// update touched takes the value held here: the canonical JSON of a Doc or
// Graph, or nil when the update removed that rendition or replaced it with
// legacy HTML or JS, so a stale source never outlives what it rendered and a
// later re-render or present_source cannot bring it back. An untouched
// source is kept.
type sourcePlan struct {
	setDoc, setDeck, setGraph bool
	doc, deck, graph          []byte
}

// apply returns src with the touched sources replaced.
func (p sourcePlan) apply(src store.Sources) store.Sources {
	if p.setDoc {
		src.Doc = p.doc
	}
	if p.setDeck {
		src.Deck = p.deck
	}
	if p.setGraph {
		src.Graph = p.graph
	}
	return src
}

// compiledUpdate is an update rendered under one title: the patch for the
// page and the plan for its sources. baseTitle is the stored title it was
// compiled under; it decides a recompile only for an update that leaves the
// title alone, since one that sets a title compiled under that.
type compiledUpdate struct {
	baseTitle string
	patch     store.Patch
	plan      sourcePlan
}

func (h *handlers) handleUpdate(
	ctx context.Context,
	req *mcp.CallToolRequest,
	in updateInput,
) (*mcp.CallToolResult, pageOutput, error) {
	// The current page is read first, before any rendering: on a shared
	// instance only the author may write, and an update from the wrong key
	// must cost this instance nothing but a store read. The author never
	// changes, so the check holds for the edit below.
	cur, err := h.store.Get(ctx, in.ID)
	if err != nil {
		return nil, pageOutput{}, err
	}
	if h.mode == ModeShared {
		if err := author.Check(cur.Author, header(req)); err != nil {
			return nil, pageOutput{}, err
		}
	}
	ing := h.newImageIngest()
	in, err = ing.update(in)
	if err != nil {
		return nil, pageOutput{}, err
	}
	// Compiling before the edit refuses a malformed Doc or Graph before
	// anything is written, image files included.
	compiled, err := resolveUpdate(in, cur.Title)
	if err != nil {
		return nil, pageOutput{}, err
	}
	if err := ing.commit(); err != nil {
		return nil, pageOutput{}, err
	}
	var written store.Snapshot
	p, err := h.store.Edit(ctx, in.ID, capture(h.renewing(h.updateEdit(in, compiled)), &written))
	if err != nil {
		return nil, pageOutput{}, err
	}
	notify.Emit(notify.Event{
		Source: "present", Level: "info", Kind: "present.page.updated",
		Title: "page updated: " + p.Title,
		Tags:  map[string]string{"id": p.ID, "title": p.Title},
	})
	out := pageOutputFor(p, h.url(req, p.ID))
	out.Warnings, out.More = pageWarnings(writtenFindings(p.Title, written))
	return nil, out, nil
}

// updateEdit is the store edit an update runs: the page and its sources
// change in one write. compiled was rendered under the title read before the
// edit; when the update leaves the title alone and another writer changed it
// since, the inputs are compiled again under the title the page has now,
// because a Doc renders its title into the hero.
func (h *handlers) updateEdit(in updateInput, compiled compiledUpdate) store.EditFunc {
	return func(cur store.Snapshot) (store.Snapshot, error) {
		u := compiled
		if in.Title == nil && cur.Page.Title != u.baseTitle {
			var err error
			if u, err = resolveUpdate(in, cur.Page.Title); err != nil {
				return store.Snapshot{}, err
			}
		}
		next := cur
		next.Page.Apply(u.patch)
		// A page that has something to show keeps something to show. A page
		// from before decks that has neither rendition (empty content was
		// accepted then) still takes title, graph, and reference updates.
		if (cur.Page.HasBrief || cur.Page.HasDeck) && !next.Page.HasBrief && !next.Page.HasDeck {
			return store.Snapshot{}, errLastRendition
		}
		next.Sources = u.plan.apply(cur.Sources)
		return next, nil
	}
}

// resolveUpdate renders the inputs an update carries into the patch for the
// page and the plan for its sources. It touches no store, so a malformed
// Doc or Graph fails before anything is written. curTitle is the page's
// title as stored: a Doc renders its title into the hero, so an update that
// leaves the title alone must still compile under it.
func resolveUpdate(in updateInput, curTitle string) (compiledUpdate, error) {
	title := curTitle
	if in.Title != nil {
		title = *in.Title
	}
	u := compiledUpdate{baseTitle: curTitle, patch: store.Patch{Title: in.Title}}
	var content, deck render.Compiled
	if in.Content != nil {
		var err error
		if content, err = resolveContent(*in.Content, title); err != nil {
			return compiledUpdate{}, fmt.Errorf("content: %w", err)
		}
		u.patch.Content = &content.HTML
		u.plan.setDoc, u.plan.doc = true, content.JSON
	}
	if in.Deck != nil {
		var err error
		if deck, err = resolveDeck(*in.Deck, title); err != nil {
			return compiledUpdate{}, err
		}
		u.patch.Deck = &deck.HTML
		u.plan.setDeck, u.plan.deck = true, deck.JSON
	}
	if err := checkRenditions(content.Doc, deck.Doc); err != nil {
		return compiledUpdate{}, err
	}
	if in.Graph != nil {
		graph, graphJSON, err := resolveGraph(*in.Graph)
		if err != nil {
			return compiledUpdate{}, fmt.Errorf("graph: %w", err)
		}
		u.patch.Graph = &graph
		u.plan.setGraph, u.plan.graph = true, graphJSON
	}
	if in.References != nil {
		refs := toStoreRefs(*in.References)
		u.patch.References = &refs
	}
	return u, nil
}

// ── list ──

type listItem struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	URL       string `json:"url"`
	Version   int    `json:"version"`
	UpdatedAt string `json:"updated_at"`
	HasDoc    bool   `json:"has_doc"            jsonschema:"true when the page has a persisted Doc source; present_source returns it ready for editing"`
	HasBrief  bool   `json:"has_brief"          jsonschema:"true when the page has content (the scrollable brief)"`
	HasDeck   bool   `json:"has_deck"           jsonschema:"true when the page has a slide deck"`
	DeckURL   string `json:"deck_url,omitempty" jsonschema:"where the slide deck opens; set when the page has one"`
}

type listOutput struct {
	Pages []listItem `json:"pages"`
}

func (h *handlers) handleList(
	ctx context.Context,
	req *mcp.CallToolRequest,
	_ struct{},
) (*mcp.CallToolResult, listOutput, error) {
	pages, err := h.store.ListMeta(ctx)
	if err != nil {
		return nil, listOutput{}, err
	}
	out := listOutput{Pages: make([]listItem, 0, len(pages))}
	for _, p := range pages {
		urls := pageOutputFor(p, h.url(req, p.ID))
		out.Pages = append(out.Pages, listItem{
			ID: p.ID, Title: p.Title, URL: urls.URL,
			Version: p.Version, UpdatedAt: p.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z"),
			HasDoc: p.HasDoc, HasBrief: p.HasBrief, HasDeck: p.HasDeck, DeckURL: urls.DeckURL,
		})
	}
	return nil, out, nil
}

// ── open ──

type openInput struct {
	ID   string `json:"id"             jsonschema:"page id to open in the browser"`
	Deck bool   `json:"deck,omitempty" jsonschema:"open the page's slide deck instead of its content"`
}

type openOutput struct {
	URL    string `json:"url"`
	Opened bool   `json:"opened"`
}

func (h *handlers) handleOpen(
	ctx context.Context,
	req *mcp.CallToolRequest,
	in openInput,
) (*mcp.CallToolResult, openOutput, error) {
	// Confirm the page exists before launching a browser at a dead URL.
	p, err := h.store.Get(ctx, in.ID)
	if err != nil {
		return nil, openOutput{}, err
	}
	urls := pageOutputFor(p, h.url(req, in.ID))
	url := urls.URL
	if in.Deck {
		if !p.HasDeck {
			return nil, openOutput{}, store.ErrNoDeck
		}
		url = urls.DeckURL
	}
	if err := h.open(url); err != nil {
		return nil, openOutput{URL: url, Opened: false}, fmt.Errorf("open %s: %w", url, err)
	}
	return nil, openOutput{URL: url, Opened: true}, nil
}

// ── deck ──

type deckInput struct {
	ID     string `json:"id"              jsonschema:"page id whose deck is open in the browser"`
	Action string `json:"action"          jsonschema:"start | stop | next | prev | goto"`
	Slide  int    `json:"slide,omitempty" jsonschema:"1-based slide number; required for goto, ignored otherwise"`
}

type deckOutput struct {
	Seq     int64  `json:"seq"             jsonschema:"sequence number of the command; every open deck tab applies commands newer than the one it last saw"`
	Action  string `json:"action"`
	Slide   int    `json:"slide,omitempty"`
	DeckURL string `json:"deck_url"`
}

// handleDeck records a remote command for the page's open deck tabs. The
// tool is registered only when the store relays commands, but the handler
// checks again so a call can never reach a store that does not.
func (h *handlers) handleDeck(
	ctx context.Context,
	req *mcp.CallToolRequest,
	in deckInput,
) (*mcp.CallToolResult, deckOutput, error) {
	dc, ok := h.deckController()
	if !ok {
		return nil, deckOutput{}, errors.New("this store cannot relay deck commands")
	}
	cmd, err := dc.SendDeckCommand(ctx, in.ID, in.Action, in.Slide)
	if err != nil {
		return nil, deckOutput{}, err
	}
	notify.Emit(notify.Event{
		Source: "present", Level: "info", Kind: "present.deck.command",
		Title: "deck command: " + cmd.Action,
		Tags:  map[string]string{"id": in.ID, "action": cmd.Action},
	})
	return nil, deckOutput{
		Seq: cmd.Seq, Action: cmd.Action, Slide: cmd.Slide,
		DeckURL: deckURL(h.url(req, in.ID)),
	}, nil
}

// ── doctor ──

type doctorInput struct{}

// handleDoctor runs the same checks as `present doctor` and returns the
// report. A failing check is a result, not a tool error: the caller asked
// what is wrong, and an error would hide the answer behind a transport
// failure.
func (h *handlers) handleDoctor(
	ctx context.Context,
	_ *mcp.CallToolRequest,
	_ doctorInput,
) (*mcp.CallToolResult, doctor.Report, error) {
	return nil, doctor.Collect(ctx, h.checks(ctx)), nil
}

// ── share ──

type shareInput struct {
	ID        string `json:"id"                  jsonschema:"local page id to share"`
	Ephemeral bool   `json:"ephemeral,omitempty" jsonschema:"expire the shared copy 30 days after the last share instead of keeping it until unshared"`
}

type shareOutput struct {
	URL       string         `json:"url"`
	Ephemeral bool           `json:"ephemeral"`
	ExpiresAt string         `json:"expires_at,omitempty"`
	SharedAt  string         `json:"shared_at"`
	Warnings  []shareWarning `json:"warnings,omitempty" jsonschema:"what may make the copy draw wrong on the shared instance; the page is shared either way"`
}

// ruleRenderLevel names the share warning for an instance whose client code
// is older than this binary's.
const ruleRenderLevel = "render-level"

// shareWarning is a share's warning in the shape the lint's warnings take
// in present_create, so a caller reads both the same way.
type shareWarning struct {
	Rule    string `json:"rule"`
	Where   string `json:"where"`
	Message string `json:"message"`
}

func (h *handlers) handleShare(
	ctx context.Context,
	_ *mcp.CallToolRequest,
	in shareInput,
) (*mcp.CallToolResult, shareOutput, error) {
	info, err := sharedclient.Share(ctx, h.store, h.sharer, in.ID, in.Ephemeral, h.now())
	if err != nil {
		return nil, shareOutput{}, err
	}
	out := shareOutput{
		URL:       info.URL,
		Ephemeral: info.Ephemeral,
		SharedAt:  info.SharedAt.UTC().Format(time.RFC3339),
	}
	if info.ExpiresAt != nil {
		out.ExpiresAt = info.ExpiresAt.UTC().Format(time.RFC3339)
	}
	if info.Warning != "" {
		out.Warnings = []shareWarning{
			{Rule: ruleRenderLevel, Where: h.sharer.BaseURL, Message: info.Warning},
		}
	}
	notify.Emit(notify.Event{
		Source: "present", Level: "info", Kind: "present.page.shared",
		Title: "page shared: " + in.ID,
		Tags:  map[string]string{"id": in.ID, "url": info.URL},
	})
	return nil, out, nil
}
