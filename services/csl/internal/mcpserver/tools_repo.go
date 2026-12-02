package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mad01/thismoon/kit/notify"
	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/search"
	"github.com/mad01/thismoon/services/csl/internal/syncer"
)

// repoLookupInput is the typed input for the csl_repo_lookup tool. Every
// field is a case-insensitive regex; at least one must be set, and all set
// fields must match.
type repoLookupInput struct {
	Name      string `json:"name,omitempty"      jsonschema:"case-insensitive regex or substring matched against the org/repo name (e.g. 'myrepo', 'mad01/.*'); optional when component, owner, or system is set"`
	Component string `json:"component,omitempty" jsonschema:"case-insensitive regex matched against metadata.name in the repo's root catalog descriptor (catalog-info.yaml or service-info.yaml); only repos with a descriptor can match"`
	Owner     string `json:"owner,omitempty"     jsonschema:"case-insensitive regex matched against spec.owner in the repo's root catalog descriptor (e.g. 'platform', 'group:default/platform'); only repos with a descriptor can match"`
	System    string `json:"system,omitempty"    jsonschema:"case-insensitive regex matched against spec.system in the repo's root catalog descriptor; only repos with a descriptor can match"`
	formatParam
}

// repoMatch is one entry in the csl_repo_lookup result.
type repoMatch struct {
	Name      string `json:"name"                jsonschema:"org/repo name extracted from the git remote URL"`
	Path      string `json:"path"                jsonschema:"absolute filesystem path to the repo root"`
	Remote    string `json:"remote,omitempty"    jsonschema:"full origin remote URL"`
	Host      string `json:"host,omitempty"      jsonschema:"git host extracted from remote URL (e.g. github.com, git.example.com)"`
	Component string `json:"component,omitempty" jsonschema:"metadata.name from the repo's root catalog descriptor; absent when the repo has none"`
	Owner     string `json:"owner,omitempty"     jsonschema:"spec.owner from the repo's root catalog descriptor, as written there; absent when the repo has none"`
	System    string `json:"system,omitempty"    jsonschema:"spec.system from the repo's root catalog descriptor; absent when the repo has none or declares no system"`
}

// droppedMatch is a repo the walk found and a config filter removed. It turns
// an empty matches array from "no such checkout" into "csl saw it and
// index.hosts or the exclude list took it out", which is the answer an agent
// would otherwise get wrong.
type droppedMatch struct {
	Name      string `json:"name"                jsonschema:"org/repo name extracted from the git remote URL"`
	Path      string `json:"path"                jsonschema:"absolute filesystem path to the repo root"`
	Remote    string `json:"remote,omitempty"    jsonschema:"full origin remote URL"`
	Host      string `json:"host,omitempty"      jsonschema:"git host extracted from remote URL, empty when the remote has none"`
	Component string `json:"component,omitempty" jsonschema:"metadata.name from the repo's root catalog descriptor; absent when the repo has none"`
	Owner     string `json:"owner,omitempty"     jsonschema:"spec.owner from the repo's root catalog descriptor; absent when the repo has none"`
	System    string `json:"system,omitempty"    jsonschema:"spec.system from the repo's root catalog descriptor; absent when the repo has none"`
	Reason    string `json:"reason"              jsonschema:"the setting that removed the repo from the index (index.hosts or hooks.post_merge.exclude)"`
}

// catalogFields returns the identity fields of a repo's catalog descriptor,
// or three empty strings for a repo without one, so both match shapes fill
// in the same way.
func catalogFields(r finder.Repo) (component, owner, system string) {
	if r.Catalog == nil {
		return "", "", ""
	}
	return r.Catalog.Name, r.Catalog.Owner, r.Catalog.System
}

// repoLookupOutput is the structured output of the csl_repo_lookup tool.
type repoLookupOutput struct {
	Matches []repoMatch    `json:"matches"           jsonschema:"matching repos; empty when csl found no local checkout, or when a config filter dropped it (see dropped)"`
	Dropped []droppedMatch `json:"dropped,omitempty" jsonschema:"matching repos the walk found but index.hosts or hooks.post_merge.exclude removed; present only when matches is empty"`
}

func registerRepoTools(s *mcp.Server) {
	addFormattedTool(s, &mcp.Tool{
		Name: "csl_repo_lookup",
		Description: "Resolve a git repo name to its local checkout path, or find repos by catalog owner, system, or component name. " +
			"Use when the user mentions a repo by name and you need its absolute path before cd-ing, reading, or grepping inside it, " +
			"or asks which local repos a team owns or belong to a system. " +
			"name is a case-insensitive regex / substring against the org/repo name. component, owner, and system match the same way against " +
			"metadata.name, spec.owner, and spec.system in the Backstage-shaped catalog descriptor at the repo root (catalog-info.yaml or service-info.yaml, " +
			"or the file a root .csl-catalog.yaml points at); repos without a descriptor never match those three. Set at least one field; all set fields must match. " +
			"Each match carries the descriptor's component, owner, and system when it has one. " +
			"Returns an empty matches array if the repo isn't checked out locally. When a dropped array comes back beside it, csl found the checkout but a config filter (index.hosts or hooks.post_merge.exclude) removed it: report the reason rather than calling the repo missing. " +
			"Empty matches with no dropped means the repo isn't present under csl's dirs; tell the user so and don't guess a path under ~/code/src/... or elsewhere.",
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:  true,
			OpenWorldHint: new(false),
		},
		Meta: mcp.Meta{alwaysLoadKey: true},
	}, handleRepoLookup, nil)

	addFormattedTool(s, &mcp.Tool{
		Name: "csl_repo_info",
		Description: "Check repo health before starting work. " +
			"Returns git state (branch, dirty files, modified/untracked counts), index staleness, and an action field " +
			"indicating what to do: \"ready\" (good to go), \"commit_or_stash\" (dirty working tree), " +
			"\"pull_recommended\" (index stale >30min, likely behind remote), \"needs_reindex\" (local changes not in search index), " +
			"\"error\" (git did not answer in time, so the state is unknown; the error field says why). " +
			"Use this BEFORE creating branches or making changes to a repo.",
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:  true,
			OpenWorldHint: new(false),
		},
		Meta: mcp.Meta{alwaysLoadKey: true},
	}, handleRepoInfo, nil)

	addFormattedTool(s, &mcp.Tool{
		Name: "csl_repo_health",
		Description: "Report git health across every local checkout: which ones hold uncommitted or unpushed work. " +
			"Walks every repo and returns branch, dirty counts, and commits ahead/behind the last-fetched upstream (no network fetch). " +
			"action is one of \"commit_or_stash\" (dirty tree), \"diverged\" (ahead and behind), \"push_recommended\" (unpushed commits), " +
			"\"pull_recommended\" (behind upstream), \"no_upstream\" (branch without upstream), \"detached_head\", \"error\", \"ready\". " +
			"Default returns only repos needing attention; set all=true for the full list. " +
			"Use before a machine switch or as a hygiene sweep. Unlike csl_repo_info this runs git across the whole fleet, so it takes a few seconds; " +
			"for one repo's health including index staleness, use csl_repo_info.",
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:  true,
			OpenWorldHint: new(false),
		},
	}, handleRepoHealth, nil)

	addFormattedTool(s, &mcp.Tool{
		Name: "csl_repo_pull",
		Description: "Git pull a workspace repo with safety checks. " +
			"Warns if there are uncommitted changes or detached HEAD. Uses --ff-only (no merge commits). " +
			"Set force=true to pull even with uncommitted changes. " +
			"Use before creating branches on repos that may be out of date.",
		// A pull fetches from the remote (open world) and rewrites the working
		// tree (destructive), but converges on the remote head, so a repeat call
		// with the same arguments applies nothing new.
		Annotations: &mcp.ToolAnnotations{
			DestructiveHint: new(true),
			IdempotentHint:  true,
			OpenWorldHint:   new(true),
		},
	}, handleRepoPull, nil)

	addFormattedTool(s, &mcp.Tool{
		Name: "csl_repo_reindex",
		Description: "Reindex a specific repo in the local zoekt search index. " +
			"Use after making significant changes to ensure csl_search results are current, " +
			"or when csl_repo_info reports needs_reindex. " +
			"The call blocks until indexing finishes and returns the measured duration: typically sub-second for small repos, a few seconds for large ones. " +
			"It takes the same index lock as csl sync and the csl web refresher; while one of those is writing, the call fails with a retry hint instead of racing it.",
		// Rebuilding the shards overwrites the repo's existing index entry
		// (destructive) from local state only (closed world); running it twice
		// on an unchanged tree leaves the same index behind.
		Annotations: &mcp.ToolAnnotations{
			DestructiveHint: new(true),
			IdempotentHint:  true,
			OpenWorldHint:   new(false),
		},
	}, handleRepoReindex, nil)
}

func handleRepoLookup(
	_ context.Context,
	_ *mcp.CallToolRequest,
	in repoLookupInput,
) (*mcp.CallToolResult, repoLookupOutput, error) {
	q := finder.Query{
		Name:      in.Name,
		Component: in.Component,
		Owner:     in.Owner,
		System:    in.System,
	}
	match, err := q.RegexMatcher()
	if err != nil {
		return nil, repoLookupOutput{}, err
	}

	cfg, err := config.Load()
	if err != nil {
		return nil, repoLookupOutput{}, fmt.Errorf("load csl config: %w", err)
	}

	repos, dropped, err := cfg.DiscoverReposReport()
	if err != nil {
		return nil, repoLookupOutput{}, fmt.Errorf("walk repos: %w", err)
	}

	matches := make([]repoMatch, 0, 4)
	for _, r := range repos {
		if !match(r) {
			continue
		}
		component, owner, system := catalogFields(r)
		matches = append(matches, repoMatch{
			Name:      r.Name,
			Path:      r.Path,
			Remote:    r.Remote,
			Host:      r.Host,
			Component: component,
			Owner:     owner,
			System:    system,
		})
	}
	out := repoLookupOutput{Matches: matches}
	if len(matches) > 0 {
		return nil, out, nil
	}
	// Nothing indexed matched. Before the caller concludes the repo is not
	// checked out, say whether a filter is what hid it.
	for _, d := range dropped {
		if !match(d.Repo) {
			continue
		}
		component, owner, system := catalogFields(d.Repo)
		out.Dropped = append(out.Dropped, droppedMatch{
			Name:      d.Repo.Name,
			Path:      d.Repo.Path,
			Remote:    d.Repo.Remote,
			Host:      d.Repo.Host,
			Component: component,
			Owner:     owner,
			System:    system,
			Reason:    d.Reason(),
		})
	}
	return nil, out, nil
}

// --- csl_repo_info ---

type repoInfoInput struct {
	Name string `json:"name" jsonschema:"case-insensitive regex or substring matched against the repo name"`
	formatParam
}

type repoInfoMatch struct {
	Name           string `json:"name"             jsonschema:"org/repo name"`
	Path           string `json:"path"             jsonschema:"absolute filesystem path"`
	Remote         string `json:"remote,omitempty" jsonschema:"full origin remote URL"`
	Host           string `json:"host,omitempty"   jsonschema:"git host"`
	Branch         string `json:"branch"           jsonschema:"current git branch"`
	Dirty          bool   `json:"dirty"            jsonschema:"working tree has uncommitted changes; unknown when error is set"`
	ModifiedFiles  int    `json:"modified_files"   jsonschema:"count of modified tracked files"`
	UntrackedFiles int    `json:"untracked_files"  jsonschema:"count of untracked files"`
	IndexStale     bool   `json:"index_stale"      jsonschema:"zoekt index doesn't reflect current state, or git could not tell (error set)"`
	IndexedAt      string `json:"indexed_at"       jsonschema:"when last indexed (RFC3339 or never)"`
	Action         string `json:"action"           jsonschema:"suggested action: ready, commit_or_stash, pull_recommended, needs_reindex, error"`
	Error          string `json:"error,omitempty"  jsonschema:"why git could not read the repo's state, such as a git that ran past its time limit"`
}

type repoInfoOutput struct {
	Matches []repoInfoMatch `json:"matches" jsonschema:"matching repos with health info"`
}

func handleRepoInfo(
	_ context.Context,
	_ *mcp.CallToolRequest,
	in repoInfoInput,
) (*mcp.CallToolResult, repoInfoOutput, error) {
	re, err := finder.CompileMatcher(in.Name)
	if err != nil {
		return nil, repoInfoOutput{}, err
	}

	cfg, err := config.Load()
	if err != nil {
		return nil, repoInfoOutput{}, fmt.Errorf("load csl config: %w", err)
	}

	repos, err := cfg.DiscoverRepos()
	if err != nil {
		return nil, repoInfoOutput{}, fmt.Errorf("walk repos: %w", err)
	}

	indexDir, err := search.DefaultIndexDir()
	if err != nil {
		return nil, repoInfoOutput{}, fmt.Errorf("index dir: %w", err)
	}

	state, err := search.LoadState(indexDir)
	if err != nil {
		return nil, repoInfoOutput{}, fmt.Errorf("load index state: %w", err)
	}

	matches := make([]repoInfoMatch, 0, 4)
	for _, r := range repos {
		if !re.MatchString(r.Name) {
			continue
		}

		m := repoInfoMatch{
			Name:   r.Name,
			Path:   r.Path,
			Remote: r.Remote,
			Host:   r.Host,
		}

		// Git state. A git that ran past its bound leaves the state unknown,
		// which the match says instead of a clean tree; no second git runs.
		fp, err := search.Fingerprint(r.Path)
		switch {
		case errors.Is(err, search.ErrGitTimeout):
			m.Error = err.Error()
		case err == nil:
			m.Branch = fp.Branch
			m.Dirty = fp.Dirty
		}

		if m.Error == "" {
			mod, untracked, err := search.DirtyInfo(r.Path)
			switch {
			case errors.Is(err, search.ErrGitTimeout):
				m.Error = err.Error()
			case err == nil:
				m.ModifiedFiles = mod
				m.UntrackedFiles = untracked
			}
		}

		// Index state
		stored, ok := state.GetRepo(r.Path)
		if !ok {
			m.IndexStale = true
			m.IndexedAt = "never"
		} else {
			m.IndexedAt = stored.IndexedAt.Format(time.RFC3339)
			m.IndexStale = m.Error != "" || stored.Fingerprint != fp.Fingerprint
		}

		// Derive action
		m.Action = deriveAction(m)
		matches = append(matches, m)
	}

	return nil, repoInfoOutput{Matches: matches}, nil
}

func deriveAction(m repoInfoMatch) string {
	if m.Error != "" {
		return "error"
	}
	if m.Dirty {
		return "commit_or_stash"
	}
	if m.IndexedAt == "never" {
		return "needs_reindex"
	}
	if m.IndexStale {
		return "needs_reindex"
	}
	// Check if index is old (>30min) — likely behind remote
	if t, err := time.Parse(time.RFC3339, m.IndexedAt); err == nil {
		if time.Since(t) > 30*time.Minute {
			return "pull_recommended"
		}
	}
	return "ready"
}

// --- csl_repo_health ---

type repoHealthInput struct {
	All   bool `json:"all,omitempty"   jsonschema:"include clean repos too; default returns only repos needing attention"`
	Fresh bool `json:"fresh,omitempty" jsonschema:"bypass the cached sweep and recompute now; default serves a recent cached sweep (up to a few minutes old)"`
	formatParam
}

// repoHealthEntry is one repo in the csl_repo_health result. It mirrors
// search.GitHealth with jsonschema descriptions for the tool contract.
type repoHealthEntry struct {
	Name           string `json:"name"             jsonschema:"org/repo name"`
	Path           string `json:"path"             jsonschema:"absolute filesystem path"`
	Host           string `json:"host,omitempty"   jsonschema:"git host"`
	Branch         string `json:"branch,omitempty" jsonschema:"current git branch; HEAD when detached"`
	Dirty          bool   `json:"dirty"            jsonschema:"working tree has uncommitted changes"`
	ModifiedFiles  int    `json:"modified_files"   jsonschema:"count of modified tracked files"`
	UntrackedFiles int    `json:"untracked_files"  jsonschema:"count of untracked files"`
	Ahead          int    `json:"ahead"            jsonschema:"commits on HEAD not on the upstream (unpushed work)"`
	Behind         int    `json:"behind"           jsonschema:"commits on the last-fetched upstream not on HEAD"`
	HasUpstream    bool   `json:"has_upstream"     jsonschema:"false when the branch has no upstream to compare against"`
	Action         string `json:"action"           jsonschema:"suggested action: commit_or_stash, diverged, push_recommended, pull_recommended, no_upstream, detached_head, error, ready"`
	Error          string `json:"error,omitempty"  jsonschema:"git failure for this repo; the sweep continues past it"`
}

type repoHealthOutput struct {
	Total      int               `json:"total"                 jsonschema:"repos checked"`
	Attention  int               `json:"attention"             jsonschema:"repos needing attention (action != ready)"`
	ComputedAt string            `json:"computed_at,omitempty" jsonschema:"when this sweep was computed (RFC3339); a recent cached sweep is served unless fresh=true"`
	Repos      []repoHealthEntry `json:"repos"                 jsonschema:"per-repo git health; only repos needing attention unless all=true"`
}

// mcpHealthTTL bounds how stale a cached git-health sweep the MCP tool serves
// before recomputing. A sweep spawns git subprocesses per repo, so on a large
// fleet the cache keeps repeated calls cheap; fresh=true bypasses it.
const mcpHealthTTL = 5 * time.Minute

func handleRepoHealth(
	ctx context.Context,
	_ *mcp.CallToolRequest,
	in repoHealthInput,
) (*mcp.CallToolResult, repoHealthOutput, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, repoHealthOutput{}, fmt.Errorf("load csl config: %w", err)
	}

	repos, err := cfg.DiscoverRepos()
	if err != nil {
		return nil, repoHealthOutput{}, fmt.Errorf("walk repos: %w", err)
	}

	ttl := mcpHealthTTL
	if in.Fresh {
		ttl = 0
	}
	snap := search.CachedGitHealthSweep(ctx, repos, ttl)
	out := repoHealthOutput{Total: len(snap.Entries), Repos: []repoHealthEntry{}}
	if !snap.ComputedAt.IsZero() {
		out.ComputedAt = snap.ComputedAt.UTC().Format(time.RFC3339)
	}
	for _, e := range snap.Entries {
		if e.NeedsAttention() {
			out.Attention++
		}
		if in.All || e.NeedsAttention() {
			out.Repos = append(out.Repos, repoHealthEntry(e))
		}
	}
	return nil, out, nil
}

// --- csl_repo_pull ---

type repoPullInput struct {
	Name  string `json:"name"            jsonschema:"case-insensitive regex or substring matched against the repo name; must resolve to exactly one repo"`
	Force bool   `json:"force,omitempty" jsonschema:"pull even if uncommitted changes exist"`
	formatParam
}

type repoPullOutput struct {
	Name    string `json:"name"               jsonschema:"org/repo name"`
	Path    string `json:"path"               jsonschema:"absolute filesystem path"`
	Branch  string `json:"branch"             jsonschema:"current branch"`
	Updated bool   `json:"updated"            jsonschema:"true if HEAD changed after pull"`
	Warning string `json:"warning,omitempty"  jsonschema:"warning about repo state (dirty, detached HEAD)"`
	OldHEAD string `json:"old_head,omitempty" jsonschema:"HEAD before pull"`
	NewHEAD string `json:"new_head,omitempty" jsonschema:"HEAD after pull"`
}

func handleRepoPull(
	_ context.Context,
	_ *mcp.CallToolRequest,
	in repoPullInput,
) (*mcp.CallToolResult, repoPullOutput, error) {
	if in.Name == "" {
		return nil, repoPullOutput{}, fmt.Errorf("name is required")
	}

	repo, err := resolveRepo(in.Name)
	if err != nil {
		return nil, repoPullOutput{}, err
	}

	out := repoPullOutput{
		Name: repo.Name,
		Path: repo.Path,
	}

	// Get current state
	fp, err := search.Fingerprint(repo.Path)
	if err != nil {
		return nil, repoPullOutput{}, fmt.Errorf("fingerprint %s: %w", repo.Name, err)
	}
	out.Branch = fp.Branch
	out.OldHEAD = fp.HEAD

	// Safety checks
	if fp.Branch == "HEAD" {
		out.Warning = "detached HEAD — pull may not work as expected"
		if !in.Force {
			return nil, out, nil
		}
	}
	if fp.Dirty && !in.Force {
		mod, untracked, err := search.DirtyInfo(repo.Path)
		if err != nil {
			out.Warning = fmt.Sprintf(
				"uncommitted changes (counting them failed: %v); use force=true to pull anyway", err)
			return nil, out, nil
		}
		out.Warning = fmt.Sprintf(
			"uncommitted changes (%d modified, %d untracked) — use force=true to pull anyway",
			mod,
			untracked,
		)
		return nil, out, nil
	}

	// Pull
	cmd := exec.Command("git", "pull", "--ff-only")
	cmd.Dir = repo.Path
	if pullOut, err := cmd.CombinedOutput(); err != nil {
		return nil, repoPullOutput{}, fmt.Errorf(
			"git pull in %s: %w\n%s",
			repo.Path,
			err,
			strings.TrimSpace(string(pullOut)),
		)
	}

	// The pull changed git state; drop any cached fingerprint so staleness
	// checks re-read it instead of waiting out the TTL.
	search.InvalidateFingerprint(repo.Path)

	// Check new HEAD
	fpAfter, err := search.Fingerprint(repo.Path)
	if err != nil {
		out.Warning = fmt.Sprintf("pulled, but reading the new HEAD failed, so updated is unknown: %v", err)
		return nil, out, nil
	}
	out.NewHEAD = fpAfter.HEAD
	out.Updated = out.OldHEAD != out.NewHEAD

	return nil, out, nil
}

// --- csl_repo_reindex ---

type repoReindexInput struct {
	Name string `json:"name" jsonschema:"case-insensitive regex or substring matched against the repo name; must resolve to exactly one repo"`
	formatParam
}

type repoReindexOutput struct {
	Name      string `json:"name"      jsonschema:"org/repo name"`
	Path      string `json:"path"      jsonschema:"absolute filesystem path"`
	Reindexed bool   `json:"reindexed" jsonschema:"true if indexing succeeded"`
	Duration  string `json:"duration"  jsonschema:"how long indexing took"`
}

func handleRepoReindex(
	_ context.Context,
	_ *mcp.CallToolRequest,
	in repoReindexInput,
) (*mcp.CallToolResult, repoReindexOutput, error) {
	if in.Name == "" {
		return nil, repoReindexOutput{}, fmt.Errorf("name is required")
	}

	cfg, err := config.Load()
	if err != nil {
		return nil, repoReindexOutput{}, fmt.Errorf("load csl config: %w", err)
	}
	repo, err := resolveRepoIn(cfg, in.Name)
	if err != nil {
		return nil, repoReindexOutput{}, err
	}

	indexDir, err := search.DefaultIndexDir()
	if err != nil {
		return nil, repoReindexOutput{}, fmt.Errorf("index dir: %w", err)
	}

	start := time.Now()
	if err := reindexLocked(indexDir, repo, cfg.AllowedHiddenDirs()); err != nil {
		return nil, repoReindexOutput{}, err
	}
	dur := time.Since(start)

	notify.EmitEventSync("csl", "info",
		"reindexed "+repo.Name, "",
		map[string]string{
			"repo":     repo.Name,
			"duration": dur.Truncate(time.Millisecond).String(),
		})

	return nil, repoReindexOutput{
		Name:      repo.Name,
		Path:      repo.Path,
		Reindexed: true,
		Duration:  dur.Truncate(time.Millisecond).String(),
	}, nil
}

// reindexLocked rebuilds repo's shards and records its fingerprint in
// state.json under the cross-process sync lock, so the tool never writes
// beside csl sync, the csl web refresher, or a csl index run. It takes the
// lock without waiting, as a request to a long-lived server should: a held
// lock is a tool error that names the holder and says to retry later, never
// a silent skip. The fingerprint is taken before the build, so a tree that
// changes meanwhile stays stale. A git that runs past its bound builds
// nothing and is a tool error that says so; a repo git cannot fingerprint is
// built and keeps its old state.json entry.
func reindexLocked(indexDir string, repo finder.Repo, hiddenDirs []string) error {
	unlock, err := syncer.Lock(indexDir)
	if errors.Is(err, syncer.ErrLocked) {
		return fmt.Errorf(
			"index %s: %w; a sync or background refresh is writing the index, so wait for it to finish and call csl_repo_reindex again, or call csl_doctor if none should be running",
			repo.Name,
			err,
		)
	}
	if err != nil {
		return fmt.Errorf("index %s: acquire sync lock: %w", repo.Name, err)
	}
	defer unlock()

	fp, fpErr := search.Fingerprint(repo.Path)
	if errors.Is(fpErr, search.ErrGitTimeout) {
		return fmt.Errorf(
			"index %s: %s; it is left as it was, so call csl_repo_reindex again later",
			repo.Name,
			search.TimedOutReason(),
		)
	}
	if err := search.IndexRepo(indexDir, repo, hiddenDirs); err != nil {
		return fmt.Errorf("index %s: %w", repo.Name, err)
	}
	if fpErr != nil {
		// Not a git checkout: the shards are rebuilt, and there is no
		// fingerprint for the staleness check to compare against.
		return nil
	}
	state, err := search.LoadState(indexDir)
	if err != nil {
		return fmt.Errorf("index %s: %w", repo.Name, err)
	}
	fp.IndexedAt = time.Now()
	state.SetRepo(repo.Path, fp)
	if err := state.Save(indexDir); err != nil {
		return fmt.Errorf("index %s: save state: %w", repo.Name, err)
	}
	return nil
}
