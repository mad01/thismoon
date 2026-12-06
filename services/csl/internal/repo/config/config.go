package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/mad01/thismoon/kit/confdir"
	"github.com/mad01/thismoon/kit/envdefault"
	"github.com/mad01/thismoon/kit/repofind"
	"github.com/mad01/thismoon/services/csl"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
)

const configFileName = "config.yaml"

// PathEnv names the environment variable that relocates config.yaml. The
// --config flag wins over it; both beat the default location.
const PathEnv = "CSL_CONFIG"

// Config holds the repo finder configuration.
//
// Loaded and Path describe where the values came from rather than being
// values themselves, so they carry no YAML tag and never appear in the
// config echo. Callers need them to tell the two empty states apart: a
// machine with no config file yet, which is csl's starting state and not an
// error, and a config file that configures nothing, which is a mistake worth
// reporting.
type Config struct {
	Dirs     []string       `yaml:"dirs"`
	Hooks    HooksConfig    `yaml:"hooks"`
	Sync     SyncConfig     `yaml:"sync"`
	Index    IndexConfig    `yaml:"index"`
	Semantic SemanticConfig `yaml:"semantic"`
	Daemon   DaemonConfig   `yaml:"daemon"`
	Web      WebConfig      `yaml:"web"`
	Refresh  RefreshConfig  `yaml:"refresh"`
	MCP      MCPConfig      `yaml:"mcp"`
	Ask      AskConfig      `yaml:"ask"`

	// Loaded reports whether a config file was read. False means csl is
	// running on defaults because no file exists at Path.
	Loaded bool `yaml:"-"`
	// Path is the file Load resolved, present or not, so a message can name
	// the file to create or edit.
	Path string `yaml:"-"`
}

// RefreshConfig controls the background index refresh loop that `csl web`
// runs: a periodic sync (pull + reindex changed repos) sharing the sync lock
// with the manual `csl sync` command.
type RefreshConfig struct {
	// Enabled gates the periodic background refresh. Unset means enabled — a
	// pointer distinguishes "not configured" from an explicit false. Manual
	// refresh from the web UI works either way.
	Enabled *bool `yaml:"enabled"`
	// IntervalMinutes is how often the background refresh runs. Zero or
	// negative means the default (15 minutes).
	IntervalMinutes int `yaml:"interval_minutes"`
}

// WebConfig tells the other csl surfaces where the web UI is reachable.
type WebConfig struct {
	// BaseURL is the web UI's base URL, used by csl_show_file to build the
	// links it opens. Empty derives it from the port csl resolves (CSL_PORT,
	// else 7424); set it to http://csl.this when the UI is fronted by d-man,
	// which no local port can describe.
	BaseURL string `yaml:"base_url"`
}

// MCPConfig controls the MCP server (`csl mcp`).
type MCPConfig struct {
	// ResponseFormat is the response_format every MCP tool uses when a call
	// does not pass one: text, json, jsonl, toon, csv, markdown-kv, or xml.
	// Empty means the built-in default (text). A tool call's response_format
	// parameter always wins over this key.
	ResponseFormat string `yaml:"response_format"`
}

// AskConfig picks the worker model csl_ask and `csl ask` hand a question
// to. None of it is validated at load: a typo here must not take search
// down, so an ask call fails naming the key instead, and `csl doctor`
// reports it (the same posture as mcp.response_format).
type AskConfig struct {
	// Backend forces one provider: litellm, claude, or openrouter. Empty
	// auto-selects in kit/llm's order: a LiteLLM proxy, then the claude CLI
	// on PATH, then OpenRouter.
	Backend string `yaml:"backend"`
	// Model is the canonical Anthropic model id, which each backend
	// translates for its provider. Empty means csl.DefaultAskModel.
	Model string `yaml:"model"`
	// Effort is the worker's reasoning effort: low, medium, high, xhigh, or
	// max. Empty means csl.DefaultAskEffort.
	Effort string `yaml:"effort"`
}

// DaemonConfig controls the background search daemon.
type DaemonConfig struct {
	// IdleTimeoutMinutes is how long the daemon stays alive with no queries
	// before exiting. Higher values keep the zoekt shards and semantic stores
	// warm at the cost of resident memory. Zero or negative means the default
	// (10 minutes).
	IdleTimeoutMinutes int `yaml:"idle_timeout_minutes"`
}

// SemanticConfig controls the optional semantic (vector) search path. It is
// independent of the lexical zoekt index and off by default — building the
// embedding index (`csl index --semantic-all`) and loading the embedding model
// into the daemon only happen when explicitly opted in.
type SemanticConfig struct {
	// Enabled gates whether the search daemon loads the semantic index and
	// embedding model at startup. When false the daemon serves lexical search
	// only; the in-process CLI/MCP/web paths still work for ad-hoc queries.
	Enabled bool `yaml:"enabled"`
	// Sync controls whether `csl sync` also re-embeds the changed files of
	// changed repos (incrementally, best-effort). Default false: sync stays
	// lexical-only and embeddings refresh via the manual `csl index --semantic`
	// command. When true, the semantic pass runs after the lexical reindex and
	// never fails the sync if the model or backend is unavailable.
	Sync bool `yaml:"sync"`
	// OllamaURL is the base URL of the Ollama server that serves the embedding
	// model. Empty means http://localhost:11434.
	OllamaURL string `yaml:"ollama_url"`
	// EmbedModel is the Ollama embedding model. Empty means the compiled-in
	// default (jina-code-v2, see semantic.defaultOllamaModel).
	// Changing the model (or its dimensionality) triggers a full re-embed of
	// every store on the next index run.
	EmbedModel string `yaml:"embed_model"`
	// Dim is the embedding dimensionality of EmbedModel. Zero means 768, the
	// width of the default model (jina-code-v2); any other model needs its
	// own width set here. Stores record the dimensionality they were built
	// with, so a mismatch is detected as a model swap and re-embeds.
	Dim int `yaml:"dim"`
	// Docs is the docs index: semantic search over the markdown of the
	// sources it lists, with a model of its own. It has its own switch,
	// Docs.Enabled, and works whether or not Enabled is set.
	Docs DocsConfig `yaml:"docs"`
}

// DocsConfig configures the docs index. It shares OllamaURL with the code
// index and nothing else: its own model, its own store directory.
type DocsConfig struct {
	// Enabled turns the docs index on; it is off by default. Off, csl never
	// calls the docs model, builds no docs store and registers no docs tool,
	// even with sources listed, so a shared config can carry the source list
	// to a machine that cannot run the model. On needs at least one source.
	Enabled bool `yaml:"enabled"`
	// EmbedModel is the Ollama model the docs index embeds with. Empty means
	// the compiled-in default (qwen3-embedding:0.6b, see
	// semantic.DefaultDocsModel).
	EmbedModel string `yaml:"embed_model"`
	// Dim is the embedding width of EmbedModel. Zero means the default
	// model's width (1024).
	Dim int `yaml:"dim"`
	// ModelSHA256 pins the file Ollama loads for EmbedModel: the SHA-256 of
	// its bytes, 64 hex characters, lowercased at load. Set, csl hashes that
	// file and embeds nothing unless it matches; empty means no pin.
	ModelSHA256 string `yaml:"model_sha256"`
	// Sources are the repos whose markdown the docs index holds. A repo not
	// listed here is never embedded into it.
	Sources []DocsSource `yaml:"sources"`
}

// DocsSource is one entry in semantic.docs.sources: a repo, and the folders
// inside it that hold its docs.
type DocsSource struct {
	// Repo is the org/repo name csl gives the checkout ('csl repo --list').
	Repo string `yaml:"repo"`
	// Paths are the repo-relative folders (or files) the source covers, at
	// least one; "." alone is the whole repo. Load cleans each entry, so
	// "docs/adr/" and "docs/adr" are the same folder.
	Paths []string `yaml:"paths"`
}

// IndexConfig holds configuration that controls which repos are included in the search index.
type IndexConfig struct {
	// Hosts is an allowlist of git hostnames. When non-empty, only repos whose
	// remote origin hostname matches one of the listed values are indexed.
	// An empty list means all repos are included (no filtering).
	// Example: ["github.com", "githost.example.com"]
	Hosts []string `yaml:"hosts"`
	// AllowHiddenDirs are hidden directory names the file walk enters on top
	// of the built-in .github and .claude. Names, not paths: each starts with
	// a dot, and .git is refused. Files under them are indexed only when git
	// tracks them. Example: [".circleci", ".gitlab"]
	AllowHiddenDirs []string `yaml:"allow_hidden_dirs"`
}

// SyncConfig holds configuration for `csl sync`.
type SyncConfig struct {
	Concurrency int `yaml:"concurrency"`
}

// EffectiveConcurrency returns the configured pull concurrency, defaulting to 8.
func (c *SyncConfig) EffectiveConcurrency() int {
	if c.Concurrency > 0 {
		return c.Concurrency
	}
	return 8
}

// HooksConfig holds configuration for git hooks managed by csl.
type HooksConfig struct {
	PostMerge PostMergeHook `yaml:"post_merge"`
}

// PostMergeHook configures the legacy post-merge hook installer.
//
// DEPRECATED: csl no longer manages post-merge hooks — suspenders is now the
// single git-hook manager and feeds csl's reindex queue via a `csl-reindex`
// post_merge entry. csl still owns draining/indexing that queue.
// Enabled defaults to false (the zero value) for new configs; `csl hooks
// install` is retained only for backwards compatibility and prints a
// deprecation notice. Use `csl hooks uninstall` to remove any existing hooks.
//
// When enabled, `csl hooks install` writes .git/hooks/post-merge into every
// repo discovered via Dirs, except those listed in Exclude.
// Exclude entries are matched against both the repo's absolute path and its
// org/repo name (exact match, no globs).
type PostMergeHook struct {
	Enabled bool     `yaml:"enabled"`
	Exclude []string `yaml:"exclude"`
}

// IsExcluded reports whether the given repo (by absolute path or org/repo name)
// should be skipped by the hook installer.
func (h *PostMergeHook) IsExcluded(repoPath, repoName string) bool {
	if h == nil {
		return false
	}
	for _, e := range h.Exclude {
		e = repofind.ExpandHome(e)
		if e == repoPath || e == repoName {
			return true
		}
	}
	return false
}

// PartitionExcluded splits repos into the ones the exclude list keeps and the
// ones it removes. Every path that indexes (lexical or semantic) reaches it
// through DiscoverReposReport, so an excluded repo can never enter the index,
// and the second return is what explains a repo that went missing.
func (h *PostMergeHook) PartitionExcluded(repos []finder.Repo) ([]finder.Repo, []finder.Dropped) {
	if h == nil || len(h.Exclude) == 0 {
		return repos, nil
	}
	kept := make([]finder.Repo, 0, len(repos))
	var dropped []finder.Dropped
	for _, r := range repos {
		if h.IsExcluded(r.Path, r.Name) {
			dropped = append(dropped, finder.Dropped{Repo: r, Kind: finder.DropExcluded})
			continue
		}
		kept = append(kept, r)
	}
	return kept, dropped
}

// DropCounts summarizes dropped repos by the rule that removed them, so a
// report can say how many and which setting without listing every repo.
type DropCounts struct {
	Host     int // removed by the index.hosts allowlist
	NoRemote int // the subset of Host with no origin remote at all
	Excluded int // removed by hooks.post_merge.exclude
}

// CountDrops tallies dropped repos by rule.
func CountDrops(dropped []finder.Dropped) DropCounts {
	var c DropCounts
	for _, d := range dropped {
		switch d.Kind {
		case finder.DropHost:
			c.Host++
		case finder.DropNoRemote:
			c.Host++
			c.NoRemote++
		case finder.DropExcluded:
			c.Excluded++
		}
	}
	return c
}

// Summary renders the counts as "3 dropped by index.hosts (1 with no remote),
// 2 excluded", leaving out the parts that are zero. It is empty when nothing
// was dropped.
func (c DropCounts) Summary() string {
	var parts []string
	if c.Host > 0 {
		part := fmt.Sprintf("%d dropped by index.hosts", c.Host)
		if c.NoRemote > 0 {
			part += fmt.Sprintf(" (%d with no remote)", c.NoRemote)
		}
		parts = append(parts, part)
	}
	if c.Excluded > 0 {
		parts = append(parts, fmt.Sprintf("%d excluded", c.Excluded))
	}
	return strings.Join(parts, ", ")
}

// DiscoverRepos walks the configured dirs (filtered by the host allowlist) and
// drops any repo on the exclude list. It is the single entry point every
// search, health, and read surface should use instead of calling
// finder.FilteredWalk directly, so an excluded repo is invisible everywhere,
// not just at index time.
func (c *Config) DiscoverRepos() ([]finder.Repo, error) {
	repos, _, err := c.DiscoverReposReport()
	return repos, err
}

// DiscoverReposReport is DiscoverRepos with the discarded repos kept: the
// first return is what every csl surface sees, the second is every repo the
// walk found and a filter removed, each carrying the setting that removed it.
// A repo dropped by index.hosts or the exclude list is invisible everywhere
// else, and nothing about the checkout says why, so `csl repo --list
// --skipped` and `csl doctor` read this to make the answer one command away.
func (c *Config) DiscoverReposReport() ([]finder.Repo, []finder.Dropped, error) {
	walked, dropped, err := finder.FilteredWalkReport(c.Dirs, c.Index.Hosts)
	if err != nil {
		return nil, nil, err
	}
	kept, excluded := c.Hooks.PostMerge.PartitionExcluded(walked)
	return kept, append(dropped, excluded...), nil
}

// EmptyResultHint explains an empty repo list in terms of the config file:
// which file to create on a machine that has none, which file to fix on one
// that does. Callers print it beside the empty result rather than instead of
// it — the empty answer is correct, the hint says how to get a fuller one.
// Safe to call on a nil receiver.
func (c *Config) EmptyResultHint() string {
	if c == nil || !c.Loaded {
		return "no config file yet: create " + c.hintPath() +
			" with a 'dirs' list naming the directories that hold your checkouts"
	}
	return "no git repos found under the dirs in " + c.hintPath()
}

// EmptyDiscoveryHint explains an empty repo list from a discovery report. It
// is EmptyResultHint plus the case only the report can see: the walk found
// repos and a filter took every one of them, where the dirs list is already
// right and index.hosts or the exclude list is what to look at. Safe to call
// on a nil receiver.
func (c *Config) EmptyDiscoveryHint(dropped []finder.Dropped) string {
	if c == nil || !c.Loaded || len(dropped) == 0 {
		return c.EmptyResultHint()
	}
	return fmt.Sprintf(
		"%d git repos found under the dirs in %s and every one was dropped: %s; "+
			"run 'csl repo --list --skipped' to see them",
		len(dropped), c.hintPath(), CountDrops(dropped).Summary(),
	)
}

// hintPath names the config file a hint should point at, falling back to the
// command that prints the path when the config never resolved one.
func (c *Config) hintPath() string {
	if c != nil && c.Path != "" {
		return c.Path
	}
	return "the config file ('csl config' prints its path)"
}

// AllowedHiddenDirs returns the hidden directory names the file walk enters
// on top of the built-in ones (index.allow_hidden_dirs). Safe to call on a
// nil receiver (returns nil).
func (c *Config) AllowedHiddenDirs() []string {
	if c == nil {
		return nil
	}
	return c.Index.AllowHiddenDirs
}

// SemanticEnabled reports whether the daemon should load the semantic index and
// embedding model. Safe to call on a nil receiver (returns false).
func (c *Config) SemanticEnabled() bool {
	return c != nil && c.Semantic.Enabled
}

// SemanticSyncEnabled reports whether `csl sync` should also refresh embeddings.
// Safe to call on a nil receiver (returns false).
func (c *Config) SemanticSyncEnabled() bool {
	return c != nil && c.Semantic.Sync
}

// DocsSources returns the configured docs index sources, whether or not the
// docs index is on. Safe to call on a nil receiver (returns nil).
func (c *Config) DocsSources() []DocsSource {
	if c == nil {
		return nil
	}
	return c.Semantic.Docs.Sources
}

// NoDocsSourcesHint says where to list the docs sources, for a search kept
// to them when none is listed. Safe to call on a nil receiver.
func (c *Config) NoDocsSourcesHint() string {
	return "no docs sources to search: list them under semantic.docs.sources in " + c.hintPath()
}

// DocsEnabled reports whether the docs index is on: semantic.docs.enabled
// is true and at least one source is listed. It is the one place that
// decides; every docs build, search, sync pass and tool registration asks
// it. Safe to call on a nil receiver (returns false).
func (c *Config) DocsEnabled() bool {
	return c != nil && c.Semantic.Docs.Enabled && len(c.Semantic.Docs.Sources) > 0
}

// EffectiveWebBaseURL returns the web UI base URL without a trailing slash.
// An explicit web.base_url always wins; otherwise the URL is derived from
// the port csl resolves (CSL_PORT, else the default), so moving the UI off
// 7424 also moves the links csl_show_file hands out. Safe to call on a nil
// receiver.
func (c *Config) EffectiveWebBaseURL() string {
	if c != nil && c.Web.BaseURL != "" {
		return strings.TrimRight(c.Web.BaseURL, "/")
	}
	return csl.BaseURLForPort(csl.ResolvedPort())
}

// RefreshEnabled reports whether `csl web` should run the periodic background
// refresh. Defaults to true when unset. Safe to call on a nil receiver.
func (c *Config) RefreshEnabled() bool {
	if c == nil || c.Refresh.Enabled == nil {
		return true
	}
	return *c.Refresh.Enabled
}

// RefreshInterval returns the configured background refresh interval,
// defaulting to 15 minutes when unset or non-positive. Safe to call on a nil
// receiver.
func (c *Config) RefreshInterval() time.Duration {
	if c != nil && c.Refresh.IntervalMinutes > 0 {
		return time.Duration(c.Refresh.IntervalMinutes) * time.Minute
	}
	return 15 * time.Minute
}

// MCPResponseFormat returns the configured default MCP response format, or
// "" when unset so the caller applies the built-in default. The value is not
// validated here; mcpformat.Resolve rejects unknown names and names the key.
// Safe to call on a nil receiver.
func (c *Config) MCPResponseFormat() string {
	if c == nil {
		return ""
	}
	return c.MCP.ResponseFormat
}

// AskBackend returns the configured worker backend, or "" to auto-select.
// Safe to call on a nil receiver.
func (c *Config) AskBackend() string {
	if c == nil {
		return ""
	}
	return c.Ask.Backend
}

// AskModel returns the configured worker model, defaulting to
// csl.DefaultAskModel. Safe to call on a nil receiver.
func (c *Config) AskModel() string {
	if c != nil && c.Ask.Model != "" {
		return c.Ask.Model
	}
	return csl.DefaultAskModel
}

// AskEffort returns the configured worker reasoning effort, defaulting to
// csl.DefaultAskEffort. Safe to call on a nil receiver.
func (c *Config) AskEffort() string {
	if c != nil && c.Ask.Effort != "" {
		return c.Ask.Effort
	}
	return csl.DefaultAskEffort
}

// DaemonIdleTimeout returns the configured daemon idle timeout, defaulting to
// 10 minutes when unset or non-positive. Safe to call on a nil receiver.
func (c *Config) DaemonIdleTimeout() time.Duration {
	if c != nil && c.Daemon.IdleTimeoutMinutes > 0 {
		return time.Duration(c.Daemon.IdleTimeoutMinutes) * time.Minute
	}
	return 10 * time.Minute
}

// pinnedPath is the config file Load reads, when something pinned one.
// Empty means "resolve from the environment". The cobra root sets it from
// --config before any subcommand runs, so every surface in the process —
// CLI, MCP server, search daemon — reads the same file.
var pinnedPath string

// SetPath pins the config file Load reads, overriding CSL_CONFIG and the
// default location. Passing "" restores the resolved default.
func SetPath(path string) { pinnedPath = path }

// Path returns the config file location: the path pinned by --config, else
// CSL_CONFIG, else config.yaml under the XDG config directory
// ($XDG_CONFIG_HOME/csl, or ~/.config/csl when that variable is unset). It
// is the only file Load reads; `csl config` prints it so a diagnosis names
// the file it is talking about.
func Path() (string, error) {
	if pinnedPath != "" {
		return confdir.Expand(pinnedPath)
	}
	if p := envdefault.String(PathEnv, ""); p != "" {
		return confdir.Expand(p)
	}
	path, err := confdir.Path(csl.Component, configFileName)
	if err != nil {
		return "", err
	}
	csl.GuardTestPath("config file", path)
	return path, nil
}

// Load reads the config file Path resolves.
//
// A missing file is not an error: csl has a working set of defaults and a
// first run is expected to happen before anyone writes a config, so callers
// get an empty Config with Loaded false and Path set. What every caller then
// has is an empty repo list, which they report as the empty result it is,
// naming Path so the reader knows which file to create.
//
// A file that exists but cannot be read or parsed is still an error. That is
// a machine someone configured, and quietly running on defaults there would
// hide the mistake (docs/adr/0011).
func Load() (*Config, error) {
	path, err := Path()
	if err != nil {
		return nil, err
	}
	cfg, err := loadFrom(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return &Config{Path: path}, nil
	case err != nil:
		return nil, err
	}
	return cfg, nil
}

// LoadFrom reads config from a specific path.
func LoadFrom(path string) (*Config, error) {
	return loadFrom(path)
}

func loadFrom(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	cfg := Config{Loaded: true, Path: path}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}

	// Expand tildes once, here at the boundary, so everything downstream
	// works with real paths. An unresolvable home is an error rather than a
	// path relative to whatever directory csl happened to start in
	// (docs/adr/0011).
	if err := expandAll(cfg.Dirs); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	if err := expandAll(cfg.Hooks.PostMerge.Exclude); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	if err := validateHiddenDirs(cfg.Index.AllowHiddenDirs); err != nil {
		return nil, fmt.Errorf("parsing %s: index.allow_hidden_dirs: %w", path, err)
	}
	if err := cleanDocsSources(cfg.Semantic.Docs.Sources); err != nil {
		return nil, fmt.Errorf("parsing %s: semantic.docs.sources: %w", path, err)
	}
	if cfg.Semantic.Docs.Enabled && len(cfg.Semantic.Docs.Sources) == 0 {
		return nil, fmt.Errorf(
			"parsing %s: semantic.docs.enabled is true but semantic.docs.sources "+
				"lists no source; list at least one, or set enabled: false",
			path,
		)
	}
	pin, err := cleanModelPin(cfg.Semantic.Docs.ModelSHA256)
	if err != nil {
		return nil, fmt.Errorf("parsing %s: semantic.docs.model_sha256: %w", path, err)
	}
	cfg.Semantic.Docs.ModelSHA256 = pin

	return &cfg, nil
}

// sha256HexLen is the length of a SHA-256 written in hex.
const sha256HexLen = 64

// cleanModelPin returns pin trimmed and lowercased, or an error when it is
// set and is not a SHA-256 in hex. A pin is a literal hash only, so a value
// in another form (a "sha256:" prefix, a word) is refused rather than read.
func cleanModelPin(pin string) (string, error) {
	pin = strings.ToLower(strings.TrimSpace(pin))
	if pin == "" {
		return "", nil
	}
	if len(pin) != sha256HexLen || strings.Trim(pin, "0123456789abcdef") != "" {
		return "", fmt.Errorf(
			"%q is not a SHA-256: write the %d hex characters 'shasum -a 256' prints",
			pin, sha256HexLen,
		)
	}
	return pin, nil
}

// cleanDocsSources validates the docs sources and cleans their paths in
// place: every source names a repo, once, and lists its paths, each a
// relative folder or file inside it. A path that climbs out of the repo or
// is absolute would make the source mean something other than what it says.
func cleanDocsSources(sources []DocsSource) error {
	seen := make(map[string]bool, len(sources))
	for i := range sources {
		src := &sources[i]
		src.Repo = strings.TrimSpace(src.Repo)
		if src.Repo == "" {
			return fmt.Errorf("entry %d has no repo", i+1)
		}
		key := strings.ToLower(src.Repo)
		if seen[key] {
			return fmt.Errorf("%s is listed twice; merge its paths into one entry", src.Repo)
		}
		seen[key] = true
		if err := cleanDocsPaths(src.Paths); err != nil {
			return fmt.Errorf("%s: %w", src.Repo, err)
		}
	}
	return nil
}

// cleanDocsPaths cleans one source's paths in place. A source lists at
// least one path, and "." (the whole repo) stands alone: beside other paths
// it would make them pointless, which is almost surely a mistake.
func cleanDocsPaths(paths []string) error {
	if len(paths) == 0 {
		return errors.New(`no paths; list its folders, or write paths: ["."] for the whole repo`)
	}
	for i, p := range paths {
		cleaned, err := cleanDocsPath(p)
		if err != nil {
			return err
		}
		paths[i] = cleaned
	}
	if len(paths) > 1 && slices.Contains(paths, ".") {
		return errors.New(`"." takes the whole repo, so the other paths add nothing; ` +
			`keep "." alone or drop it`)
	}
	return nil
}

// cleanDocsPath returns p as a clean slash-separated path relative to the
// repo root, "." for the root itself, or an error naming what is wrong
// with it.
func cleanDocsPath(p string) (string, error) {
	raw := strings.TrimSpace(p)
	switch {
	case raw == "":
		return "", errors.New(`an empty path; write "." for the whole repo`)
	case strings.Contains(raw, `\`):
		return "", fmt.Errorf("%q uses a backslash; write paths with /", p)
	case path.IsAbs(raw):
		return "", fmt.Errorf("%q is absolute; paths are relative to the repo root", p)
	}
	cleaned := path.Clean(raw)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("%q climbs out of the repo", p)
	}
	return cleaned, nil
}

// validateHiddenDirs rejects allow_hidden_dirs entries the walk could not
// honour: a name without a leading dot is not hidden, a path is not a name,
// and .git holds the object store no index should ever read.
func validateHiddenDirs(names []string) error {
	for _, name := range names {
		switch {
		case name == ".git":
			return errors.New(".git can never be indexed")
		case strings.ContainsAny(name, `/\\`):
			return fmt.Errorf("%q is a path; list directory names only", name)
		case !strings.HasPrefix(name, ".") || name == "." || name == "..":
			return fmt.Errorf("%q is not a hidden directory name (must start with a dot)", name)
		}
	}
	return nil
}

// expandAll expands a leading ~ in every entry of paths, in place.
func expandAll(paths []string) error {
	for i, p := range paths {
		expanded, err := confdir.Expand(p)
		if err != nil {
			return err
		}
		paths[i] = expanded
	}
	return nil
}
