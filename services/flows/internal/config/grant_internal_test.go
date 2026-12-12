package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// dotHome makes a home directory with dirs and with each link of links,
// by its path under home, leading to its target under home.
func dotHome(t *testing.T, dirs []string, links map[string]string) string {
	t.Helper()
	home := t.TempDir()
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(home, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range links {
		if err := os.Symlink(filepath.Join(home, target), filepath.Join(home, link)); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

// TestDotLinksWalk: dotLinks returns the links among the dot entries of
// home down to the depth it is given, in name order, also inside a linked
// dot dir; not a link deeper down, nor one in an entry whose name has no
// dot. A dir it cannot read it skips.
func TestDotLinksWalk(t *testing.T) {
	home := dotHome(t, []string{".a/b/c", ".locked", "dots/d", "plain"}, map[string]string{
		".l1":       "absent",
		".a/l2":     "absent",
		".a/b/l3":   "absent",
		".a/b/c/l4": "absent",
		".linked":   "dots",
		"dots/d/l7": "absent",
		"plain/.l5": "absent",
		".locked/x": "absent",
	})
	locked := filepath.Join(home, ".locked")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	got, err := dotLinks(home, dotLimits{depth: 3, perDir: 100, total: 100})
	if err != nil {
		t.Fatalf("dotLinks: %v", err)
	}
	var want []string
	for _, rel := range []string{".a/b/l3", ".a/l2", ".l1", ".linked", ".linked/d/l7"} {
		want = append(want, filepath.Join(home, rel))
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("dotLinks =\n%q\nwant\n%q", got, want)
	}
}

// TestDotLinksCaps: past the entries the walk may read in one directory,
// or in all, dotLinks fails and names the cap, rather than return fewer
// links.
func TestDotLinksCaps(t *testing.T) {
	home := dotHome(t, []string{".a/1", ".a/2", ".a/3", ".b/1"}, nil)
	cases := []struct {
		name string
		lim  dotLimits
		want string
	}{
		{
			"per dir",
			dotLimits{depth: 3, perDir: 2, total: 100},
			filepath.Join(home, ".a") + " holds more than 2 entries",
		},
		{
			"in all",
			dotLimits{depth: 3, perDir: 100, total: 4},
			"hold more than 4 entries in their first 3 levels",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := dotLinks(home, tc.lim)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("dotLinks = %q, %v; want an error that says %q", got, err, tc.want)
			}
		})
	}
	if _, err := dotLinks(home, dotLimits{depth: 3, perDir: 3, total: 6}); err != nil {
		t.Errorf("dotLinks at the caps = %v, want no error", err)
	}
}

// TestLinkHopsCap: linkHops follows a chain of maxLinkHops links to the
// place it ends, and fails on one link more rather than stop short.
func TestLinkHopsCap(t *testing.T) {
	chain := func(n int) string { // links 0 to n-1, each to the next
		links := make(map[string]string)
		for i := range n {
			links[strconv.Itoa(i)] = strconv.Itoa(i + 1)
		}
		return dotHome(t, nil, links)
	}
	home := chain(maxLinkHops)
	hops, err := linkHops(filepath.Join(home, "0"))
	if err != nil || len(hops) != maxLinkHops ||
		hops[len(hops)-1] != filepath.Join(home, strconv.Itoa(maxLinkHops)) {
		t.Errorf(
			"linkHops of %d links = %q, %v; want each place to the end",
			maxLinkHops,
			hops,
			err,
		)
	}
	want := "starts a chain of more than " + strconv.Itoa(maxLinkHops) + " links"
	if hops, err := linkHops(filepath.Join(chain(maxLinkHops+1), "0")); err == nil ||
		!strings.Contains(err.Error(), want) {
		t.Errorf("linkHops of %d links = %q, %v; want an error that says %q",
			maxLinkHops+1, hops, err, want)
	}
}
