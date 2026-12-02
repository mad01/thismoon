package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/mad01/thismoon/services/csl/internal/indexbuild"
	"github.com/mad01/thismoon/services/csl/internal/indexbuild/indexbuildtest"
	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
	"github.com/mad01/thismoon/services/csl/internal/search"
	"github.com/mad01/thismoon/services/csl/internal/syncer"
)

// betaGammaNote is the note of a search that leaves out acme/beta and
// acme/gamma.
const betaGammaNote = "2 repo(s) in scope are not in the search index yet and are left out " +
	"(acme/beta, acme/gamma); run 'csl index' to index them"

// fleetService lays out the shared fleet with the named repos indexed and a
// daemon serving it, and returns the fleet and a Service over it.
func fleetService(t *testing.T, indexed ...string) (indexbuildtest.Fleet, *Service) {
	t.Helper()
	fleet := indexbuildtest.New(t)
	return fleet, serviceFor(t, fleet, indexed...)
}

// serviceFor indexes the named repos of fleet, starts a daemon serving it,
// and returns a Service over it.
func serviceFor(t *testing.T, fleet indexbuildtest.Fleet, indexed ...string) *Service {
	t.Helper()
	fleet.Index(t, indexed...)
	indexbuildtest.StartDaemon(t, fleet.IndexDir)
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

// webCalls are the web searches that answer from the main index: the repos
// each answer covers, sorted, and its note.
var webCalls = map[string]func(t *testing.T, svc *Service) ([]string, string){
	"search": func(t *testing.T, svc *Service) ([]string, string) {
		matches, note, err := svc.Search(context.Background(), search.SearchOptions{
			Pattern: indexbuildtest.Marker, Limit: 50, OutputMode: "files_with_matches",
		})
		if err != nil {
			t.Fatalf("Search: %v", err)
		}
		var repos []string
		for _, m := range matches {
			repos = append(repos, m.Repo)
		}
		slices.Sort(repos)
		return slices.Compact(repos), note
	},
	"hybrid": func(t *testing.T, svc *Service) ([]string, string) {
		res, err := svc.HybridSearch(context.Background(), HybridRequest{Query: indexbuildtest.Marker})
		if err != nil {
			t.Fatalf("HybridSearch: %v", err)
		}
		var repos []string
		for _, h := range res.Hits {
			repos = append(repos, h.Repo)
		}
		slices.Sort(repos)
		return slices.Compact(repos), res.Note
	},
}

// TestWebSearches_NameMissingReposAndBuildNothing: with acme/alpha indexed
// and acme/beta and acme/gamma never indexed, the web search and the hybrid
// search answer from acme/alpha with a note naming the two and csl index.
// They run no git, take no lock and write nothing.
func TestWebSearches_NameMissingReposAndBuildNothing(t *testing.T) {
	for name, call := range webCalls {
		t.Run(name, func(t *testing.T) {
			fleet, svc := fleetService(t, "acme/alpha")
			gitCalls := fleet.FakeGit(t)

			repos, note := call(t, svc)
			if !slices.Equal(repos, []string{"acme/alpha"}) {
				t.Errorf("answer covers %q, want acme/alpha only", repos)
			}
			if !strings.Contains(note, betaGammaNote) || strings.Count(note, "acme/beta") != 1 {
				t.Errorf("note = %q, want it to name acme/beta and acme/gamma once: %q", note, betaGammaNote)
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

// TestWebSearches_NothingMissingNoNote: with every repo indexed, neither
// search names a repo as missing.
func TestWebSearches_NothingMissingNoNote(t *testing.T) {
	for name, call := range webCalls {
		t.Run(name, func(t *testing.T) {
			_, svc := fleetService(t, indexbuildtest.Names...)
			repos, note := call(t, svc)
			if !slices.Equal(repos, indexbuildtest.Names) || strings.Contains(note, "search index yet") {
				t.Errorf("answer covers %q with note %q, want every repo and no missing note", repos, note)
			}
		})
	}
}

// TestWebSearches_RepoWithNoCommitsNeedsNoNote: a repo with no commits
// under the configured dirs, which git cannot fingerprint and csl index
// cannot record, is named in no note, and checking for it runs no git and
// takes no lock. Once it has a commit, the note names it.
func TestWebSearches_RepoWithNoCommitsNeedsNoNote(t *testing.T) {
	for name, call := range webCalls {
		t.Run(name, func(t *testing.T) {
			fleet := indexbuildtest.New(t)
			empty := fleet.EmptyRepo(t)
			svc := serviceFor(t, fleet, indexbuildtest.Names...)
			gitCalls := fleet.FakeGit(t)

			repos, note := call(t, svc)
			if !slices.Equal(repos, indexbuildtest.Names) || strings.Contains(note, "search index yet") {
				t.Errorf("answer covers %q with note %q, want the three fleet repos and no missing note", repos, note)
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
			if _, note := call(t, svc); !strings.Contains(note, want) {
				t.Errorf("note after the first commit = %q, want it to hold %q", note, want)
			}
		})
	}
}

// TestWebSearches_GitRefusedRepoNeedsNoNote: a repo git refused to
// fingerprint, which a csl search remembered, is named in no note, and
// checking for it runs no git and takes no lock. Once its HEAD moves (its
// first commit), the note names it, since csl index can then record it.
func TestWebSearches_GitRefusedRepoNeedsNoNote(t *testing.T) {
	for name, call := range webCalls {
		t.Run(name, func(t *testing.T) {
			fleet := indexbuildtest.New(t)
			staged := fleet.RefusedRepo(t)
			res, err := indexbuild.Builder{IndexDir: fleet.IndexDir}.Build([]finder.Repo{staged})
			if err != nil || len(res.Refused) != 1 {
				t.Fatalf("Build = %+v, %v; want acme/staged remembered as refused", res, err)
			}
			svc := serviceFor(t, fleet, indexbuildtest.Names...)
			gitCalls := fleet.FakeGit(t)

			repos, note := call(t, svc)
			if !slices.Equal(repos, indexbuildtest.Names) || strings.Contains(note, "search index yet") {
				t.Errorf("answer covers %q with note %q, want the three fleet repos and no missing note", repos, note)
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
			if _, note := call(t, svc); !strings.Contains(note, want) {
				t.Errorf("note after the first commit = %q, want it to hold %q", note, want)
			}
		})
	}
}

// TestSearchEndpoint_CarriesTheNote: /api/search passes the search's note on
// as note, where the page's status line shows it.
func TestSearchEndpoint_CarriesTheNote(t *testing.T) {
	fake := &fakeSearcher{note: betaGammaNote}
	rec := httptest.NewRecorder()
	serverWith(fake).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/search?q=foo", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var resp searchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Note != betaGammaNote {
		t.Errorf("note = %q, want %q", resp.Note, betaGammaNote)
	}
}
