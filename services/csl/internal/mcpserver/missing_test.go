package mcpserver

import (
	"context"
	"slices"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/indexbuild"
	"github.com/mad01/thismoon/services/csl/internal/indexbuild/indexbuildtest"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/syncer"
)

// missingTool is one tool call for the fleet's marker: the repos its answer
// covers, sorted, and its note.
type missingTool func(t *testing.T) ([]string, string)

// missingTools are the lexical tools that answer from the main index.
var missingTools = map[string]missingTool{
	"csl_search": func(t *testing.T) ([]string, string) {
		_, out, err := handleSearch(context.Background(), nil, searchInput{Query: indexbuildtest.Marker})
		if err != nil {
			t.Fatalf("csl_search: %v", err)
		}
		return fileRepos(out.Files), out.Note
	},
	"csl_search_multi": func(t *testing.T) ([]string, string) {
		_, out, err := handleSearchMulti(context.Background(), nil, searchMultiInput{
			Queries: []searchMultiQuery{{Query: indexbuildtest.Marker}},
		})
		if err != nil || len(out.Results) != 1 || out.Results[0].Error != "" {
			t.Fatalf("csl_search_multi: %+v, %v", out, err)
		}
		return fileRepos(out.Results[0].Files), out.Note
	},
	"csl_count": func(t *testing.T) ([]string, string) {
		_, out, err := handleCount(context.Background(), nil,
			countInput{Query: indexbuildtest.Marker, GroupBy: "repo"})
		if err != nil {
			t.Fatalf("csl_count: %v", err)
		}
		var repos []string
		for _, g := range out.Groups {
			repos = append(repos, g.Group)
		}
		slices.Sort(repos)
		return repos, out.Note
	},
}

func fileRepos(files []searchMatchFile) []string {
	var repos []string
	for _, f := range files {
		repos = append(repos, f.Repo)
	}
	slices.Sort(repos)
	return slices.Compact(repos)
}

// missingFleet lays out the shared fleet with only acme/alpha indexed, a
// daemon serving it, and git calls logged, and returns the fleet and the
// func that reads the git calls.
func missingFleet(t *testing.T) (indexbuildtest.Fleet, func() []string) {
	t.Helper()
	fleet := indexbuildtest.New(t)
	fleet.Index(t, "acme/alpha")
	indexbuildtest.StartDaemon(t, fleet.IndexDir)
	return fleet, fleet.FakeGit(t)
}

// betaGammaNote is the note of an answer that leaves out acme/beta and
// acme/gamma.
const betaGammaNote = "2 repo(s) in scope are not in the search index yet and are left out " +
	"(acme/beta, acme/gamma); run 'csl index' to index them"

// TestTools_NameMissingReposAndBuildNothing: with acme/alpha indexed and
// acme/beta and acme/gamma never indexed, each tool answers from acme/alpha
// with one note naming the two and csl index. It runs no git, takes no
// lock and writes nothing, so a call costs no more for the repos it leaves
// out.
func TestTools_NameMissingReposAndBuildNothing(t *testing.T) {
	for name, call := range missingTools {
		t.Run(name, func(t *testing.T) {
			fleet, gitCalls := missingFleet(t)

			repos, note := call(t)
			if !slices.Equal(repos, []string{"acme/alpha"}) {
				t.Errorf("answer covers %q, want acme/alpha only", repos)
			}
			if note != betaGammaNote {
				t.Errorf("note = %q, want %q", note, betaGammaNote)
			}
			if calls := gitCalls(); len(calls) != 0 {
				t.Errorf("%s ran git %d time(s): %q", name, len(calls), calls)
			}
			if syncer.Locked(fleet.IndexDir) {
				t.Errorf("%s left the sync lock held", name)
			}
			if got := indexbuildtest.Indexed(t, fleet.IndexDir); !slices.Equal(got, []string{"acme/alpha"}) {
				t.Errorf("index after %s holds %q, want acme/alpha only", name, got)
			}
		})
	}
}

// TestTools_NothingMissingNoNote: with every repo indexed, each tool covers
// all three and carries no note.
func TestTools_NothingMissingNoNote(t *testing.T) {
	for name, call := range missingTools {
		t.Run(name, func(t *testing.T) {
			fleet := indexbuildtest.New(t)
			fleet.Index(t, indexbuildtest.Names...)
			indexbuildtest.StartDaemon(t, fleet.IndexDir)

			repos, note := call(t)
			if !slices.Equal(repos, indexbuildtest.Names) || note != "" {
				t.Errorf("answer covers %q with note %q, want every repo and no note", repos, note)
			}
		})
	}
}

// TestTools_RepoWithNoCommitsNeedsNoNote: a repo with no commits under the
// configured dirs, which git cannot fingerprint and csl index cannot record,
// is named in no note, and checking for it runs no git and takes no lock.
// Once it has a commit, the note names it.
func TestTools_RepoWithNoCommitsNeedsNoNote(t *testing.T) {
	for name, call := range missingTools {
		t.Run(name, func(t *testing.T) {
			fleet := indexbuildtest.New(t)
			fleet.Index(t, indexbuildtest.Names...)
			empty := fleet.EmptyRepo(t)
			indexbuildtest.StartDaemon(t, fleet.IndexDir)
			gitCalls := fleet.FakeGit(t)

			repos, note := call(t)
			if !slices.Equal(repos, indexbuildtest.Names) || note != "" {
				t.Errorf("answer covers %q with note %q, want the three fleet repos and no note", repos, note)
			}
			if calls := gitCalls(); len(calls) != 0 {
				t.Errorf("%s ran git %d time(s): %q", name, len(calls), calls)
			}
			if syncer.Locked(fleet.IndexDir) {
				t.Errorf("%s left the sync lock held", name)
			}

			indexbuildtest.FirstCommit(t, empty)
			const want = "1 repo(s) in scope are not in the search index yet and are left out " +
				"(acme/empty); run 'csl index' to index them"
			if _, note := call(t); note != want {
				t.Errorf("note after the first commit = %q, want %q", note, want)
			}
		})
	}
}

// TestTools_GitRefusedRepoNeedsNoNote: a repo git refused to fingerprint,
// which a csl search remembered, is named in no note, and checking for it
// runs no git and takes no lock. Once its HEAD moves (its first commit),
// the note names it, since csl index can then record it.
func TestTools_GitRefusedRepoNeedsNoNote(t *testing.T) {
	for name, call := range missingTools {
		t.Run(name, func(t *testing.T) {
			fleet := indexbuildtest.New(t)
			fleet.Index(t, indexbuildtest.Names...)
			staged := fleet.RefusedRepo(t)
			res, err := indexbuild.Builder{IndexDir: fleet.IndexDir}.Build([]finder.Repo{staged})
			if err != nil || len(res.Refused) != 1 {
				t.Fatalf("Build = %+v, %v; want acme/staged remembered as refused", res, err)
			}
			indexbuildtest.StartDaemon(t, fleet.IndexDir)
			gitCalls := fleet.FakeGit(t)

			repos, note := call(t)
			if !slices.Equal(repos, indexbuildtest.Names) || note != "" {
				t.Errorf("answer covers %q with note %q, want the three fleet repos and no note", repos, note)
			}
			if calls := gitCalls(); len(calls) != 0 {
				t.Errorf("%s ran git %d time(s): %q", name, len(calls), calls)
			}
			if syncer.Locked(fleet.IndexDir) {
				t.Errorf("%s left the sync lock held", name)
			}

			indexbuildtest.FirstCommit(t, staged)
			const want = "1 repo(s) in scope are not in the search index yet and are left out " +
				"(acme/staged); run 'csl index' to index them"
			if _, note := call(t); note != want {
				t.Errorf("note after the first commit = %q, want %q", note, want)
			}
		})
	}
}

// TestSearch_ZeroHintNamesTheMissingReposOnce: a search narrowed to a repo
// the index never held comes back empty with a zero-result hint that names
// it, and no note says it again.
func TestSearch_ZeroHintNamesTheMissingReposOnce(t *testing.T) {
	missingFleet(t)
	_, out, err := handleSearch(context.Background(), nil,
		searchInput{Query: indexbuildtest.Marker, Repo: "beta"})
	if err != nil {
		t.Fatal(err)
	}
	if !out.ZeroHint.NamesUnindexed() {
		t.Fatalf("zero-result hint = %+v, want it to name acme/beta as not indexed", out.ZeroHint)
	}
	if out.Note != "" {
		t.Errorf("note = %q, want none beside the hint", out.Note)
	}
}

// TestSearchMulti_NoteLeavesOutWhatAHintNames: in one csl_search_multi
// call, a query narrowed to acme/beta carries a hint naming it, so the
// call's note about another query's scope names acme/gamma only.
func TestSearchMulti_NoteLeavesOutWhatAHintNames(t *testing.T) {
	missingFleet(t)
	_, out, err := handleSearchMulti(context.Background(), nil, searchMultiInput{
		Queries: []searchMultiQuery{
			{Query: indexbuildtest.Marker, Repo: "beta"},
			{Query: indexbuildtest.Marker},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res := out.Results[0]; res.searchOutput == nil || !res.ZeroHint.NamesUnindexed() {
		t.Fatalf("first entry = %+v, want a hint naming acme/beta", res)
	}
	const want = "1 repo(s) in scope are not in the search index yet and are left out " +
		"(acme/gamma); run 'csl index' to index them"
	if out.Note != want {
		t.Errorf("note = %q, want %q", out.Note, want)
	}
}
