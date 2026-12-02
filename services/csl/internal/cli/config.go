package cli

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/mad01/thismoon/services/csl/internal/mcpformat"
	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/semantic"
)

// configReference documents every setting csl reads, shipped in the binary so
// a fresh machine can be configured from the terminal without the repo.
const configReference = `# config.yaml: every key optional.

dirs:                        # directories walked for git repos; every repo
  - ~/code/src               # found under one of them is a candidate for the
  - ~/workspace              # index (~ expands)

index:
  hosts:                     # git remote host allowlist. Only repos whose
    - github.com             # origin remote matches a listed host are indexed.
                             # Empty means index every repo found.
  allow_hidden_dirs:         # hidden directories the file walk enters on top
    - .circleci              # of the built-in .github and .claude. Names only
                             # (.git is refused); files under them are indexed
                             # only when git tracks them.

sync:
  concurrency: 8             # parallel 'git pull' workers for 'csl sync'
                             # (0 or negative means 8)

semantic:                    # optional vector search, independent of the
  enabled: false             # lexical zoekt index. 'enabled' gates whether the
                             # search daemon loads the semantic index and the
                             # embedder at startup; the in-process CLI/MCP/web
                             # paths still answer ad-hoc semantic queries.
  sync: false                # whether 'csl sync' re-embeds the changed files
                             # of changed repos after the lexical reindex.
                             # Best-effort: never fails the sync.
  ollama_url: ""             # embedding server; empty means
                             # http://localhost:11434
  embed_model: ""            # embedding model; empty means the compiled-in
                             # default (jina-code-v2)
  dim: 0                     # the model's embedding width; 0 means the default
                             # model's. Must match the model: changing either
                             # re-embeds every store on the next index run.
  docs:                      # the docs index: semantic search over the
    enabled: true            # markdown of the sources below only. Off by
                             # default: false (or unset) means no docs model
                             # call, no docs store and no csl_docs_search tool,
                             # even with sources listed. true needs a source.
                             # Independent of semantic.enabled above.
    embed_model: ""          # its own model (empty: qwen3-embedding:0.6b)
    dim: 0                   # and width (0: 1024); changing either re-embeds.
    model_sha256: ""         # pin: the SHA-256 (64 hex) of the file Ollama
                             # loads for embed_model. Set, csl hashes that
                             # file and embeds nothing unless it matches;
                             # needs Ollama on this machine. Setting,
                             # changing or dropping it re-embeds. 'csl
                             # doctor' runs the check (docs-model-pin).
    sources:                 # each an org/repo as csl names it, and the
      - repo: acme/standards # folders (or files) in it that hold its docs,
        paths: ["."]         # relative to the repo root, without '..'.
      - repo: acme/platform  # Every source lists paths; "." alone takes
        paths:               # the whole repo. Build with 'csl index
          - docs/adr/        # --docs'; 'csl sync' keeps it fresh.
          - docs/standards/

daemon:
  idle_timeout_minutes: 10   # how long the search daemon stays alive with no
                             # queries. Higher keeps the zoekt shards and
                             # semantic stores warm at the cost of resident
                             # memory; 0 or negative means 10.

refresh:
  enabled: true              # whether 'csl web' runs a periodic background
                             # sync (pull + reindex changed repos). Omitted
                             # means enabled; manual refresh from the web UI
                             # works either way.
  interval_minutes: 15       # how often the background refresh runs; 0 or
                             # negative means 15. Keep it conservative: every
                             # cycle contacts every repo's remote.

web:
  base_url: ""               # where the csl web UI is reachable, for the links
                             # csl_show_file opens; empty derives it from the
                             # port (CSL_PORT, else 7424). Set http://csl.this
                             # when fronted by d-man.

mcp:
  response_format: text      # encoding every csl MCP tool answers in when a
                             # call passes no response_format parameter of its
                             # own; the parameter always wins. One of text,
                             # json, jsonl, toon, csv, markdown-kv, xml. An
                             # unknown value fails every tool call naming this
                             # key, so a typo is loud. text is tool-specific
                             # (ripgrep-style for csl_search, key-value for
                             # most others); json is the structured object for
                             # clients that parse results.

ask:                         # the worker model csl_ask and 'csl ask' hand a
  backend: ""                # question to. backend forces litellm, claude or
                             # openrouter; empty auto-selects a LiteLLM proxy
                             # (LITELLM_BASE_URL), then the claude CLI on PATH,
                             # then OpenRouter (OPENROUTER_API_KEY). An unknown
                             # name fails every ask call naming this key, and
                             # 'csl doctor' reports it (ask-backend).
  model: claude-haiku-5-5    # canonical model id; each backend translates it
  effort: low                # reasoning effort: low, medium, high, xhigh, max

hooks:
  post_merge:                # DEPRECATED installer: suspenders owns git hooks
    enabled: false           # now and feeds the reindex queue, which csl still
                             # drains. Only 'csl hooks install' reads this flag.
    exclude:                 # still live, and shared with every index and sync
      - you/huge-repo        # path: an excluded repo never enters the index.
      - ~/code/src/scratch   # Matched against the repo's absolute path or its
                             # org/repo name: exact, no globs.

# Environment (no YAML key of their own):
#   CSL_CONFIG   moves this file; --config beats it.
#   CSL_PORT     the port csl assumes the web UI listens on: 'csl web' binds
#                it and every other surface links to it. web.base_url wins.
#   EVENTS_BASE_URL  the events service sync runs archive to; best-effort.
#   LITELLM_BASE_URL, LITELLM_API_KEY, OPENROUTER_API_KEY  the providers the
#                ask worker reaches; the claude CLI needs only PATH.
#
# A repo can also carry a .cslignore at its root (one glob per line) which
# filters both indexes. That file is per-repo, not part of this config.`

var configCmd = &cobra.Command{
	Use:   "config",
	Short: "Show the current effective config",
	Long: `Print which config file csl reads and the settings in effect after defaults
are applied.

csl reads exactly one file per run: --config when given, else CSL_CONFIG, else
config.yaml in the XDG config directory ($XDG_CONFIG_HOME/csl, or ~/.config/csl
when that is unset). There is no per-repo or per-directory override. The file is
optional and so is every key in it: a missing file leaves csl on its defaults
with no repos configured, and the header line above the output says whether the
file was loaded, absent, or unparseable.

` + configReference + `

Pair it with doctor: doctor shows the state csl resolved, config shows which
file and key to change.`,
	Args: cobra.NoArgs,
	RunE: runConfig,
}

func init() {
	rootCmd.AddCommand(configCmd)
}

func runConfig(cmd *cobra.Command, args []string) error {
	path, err := config.Path()
	if err != nil {
		return err
	}

	cfg, loadErr := config.LoadFrom(path)
	if cfg == nil {
		cfg = &config.Config{}
	}

	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "config file: %s (%s)\n\n", path, configStatus(loadErr))

	b, err := yaml.Marshal(effectiveConfig(cfg))
	if err != nil {
		return fmt.Errorf("marshaling effective config: %w", err)
	}
	_, err = out.Write(b)
	return err
}

// effectiveConfig returns a copy of cfg with every defaulted field resolved
// through the accessor that owns its default, so the printed YAML shows the
// values csl runs on rather than the blanks the file left behind.
func effectiveConfig(cfg *config.Config) config.Config {
	eff := *cfg
	eff.Sync.Concurrency = cfg.Sync.EffectiveConcurrency()
	eff.Daemon.IdleTimeoutMinutes = int(cfg.DaemonIdleTimeout() / time.Minute)
	enabled := cfg.RefreshEnabled()
	eff.Refresh.Enabled = &enabled
	eff.Refresh.IntervalMinutes = int(cfg.RefreshInterval() / time.Minute)
	eff.Semantic.Enabled = cfg.SemanticEnabled()
	eff.Semantic.Sync = cfg.SemanticSyncEnabled()
	eff.Web.BaseURL = cfg.EffectiveWebBaseURL()
	// The format default lives in mcpformat, beside the validation that
	// rejects unknown names at tool-call time.
	eff.MCP.ResponseFormat = cmp.Or(cfg.MCPResponseFormat(), mcpformat.Default)
	// An empty ask.backend stays empty: it means auto-select, which depends on
	// the environment of the process that asks, not on this file.
	eff.Ask.Model = cfg.AskModel()
	eff.Ask.Effort = cfg.AskEffort()

	// The embedding defaults live in the embedder, not in the config package;
	// building one is the only way to read them without duplicating them here.
	emb := semantic.NewOllamaEmbedder(
		cfg.Semantic.OllamaURL,
		cfg.Semantic.EmbedModel,
		cfg.Semantic.Dim,
	)
	eff.Semantic.OllamaURL = emb.Endpoint
	eff.Semantic.EmbedModel = emb.Model
	eff.Semantic.Dim = emb.Dim()
	docsEmb := semantic.NewDocsEmbedder(cfg)
	eff.Semantic.Docs.EmbedModel = docsEmb.Model
	eff.Semantic.Docs.Dim = docsEmb.Dim()

	return eff
}

// configStatus describes a config load for the header line. A broken file is
// not fatal here — the command names the problem and prints the defaults csl
// would fall back to.
func configStatus(err error) string {
	switch {
	case err == nil:
		return "loaded"
	case errors.Is(err, fs.ErrNotExist):
		return "missing, defaults in use"
	default:
		return fmt.Sprintf("parse error: %v", err)
	}
}
