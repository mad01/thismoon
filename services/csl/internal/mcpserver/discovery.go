package mcpserver

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mad01/thismoon/kit/repofind"
	"github.com/mad01/thismoon/services/csl/internal/repo/config"
	"github.com/mad01/thismoon/services/csl/internal/repo/finder"
)

// discoveryTTL bounds how long csl mcp reuses one walk of the configured
// dirs for its lexical tools. An agent sends searches and counts in bursts,
// each of which needs the repos in its scope, and on a fleet of 1,800 repos
// a walk costs tens of milliseconds warm and a few hundred cold. A repo
// cloned meanwhile shows up once the TTL runs out. search.fingerprintTTL is
// the precedent.
const discoveryTTL = 5 * time.Second

// discovery is the walk the lexical tools of this process share.
var discovery discoveryCache

// discoveryCache holds the last walk of the repo dirs and what it was for.
type discoveryCache struct {
	mu      sync.Mutex
	key     string
	at      time.Time
	repos   []finder.Repo
	dropped []finder.Dropped
}

// discover returns the repos cfg's walk finds and the ones a filter
// dropped, from a walk no older than discoveryTTL at now over the same dirs
// and filters. The lock is held across the walk, so calls that arrive
// together wait for one walk instead of each running its own. A failed walk
// is not kept. Each caller gets its own copy of the slices.
func (c *discoveryCache) discover(cfg *config.Config, now time.Time) ([]finder.Repo, []finder.Dropped, error) {
	key := discoveryKey(cfg)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.key != key || now.Sub(c.at) >= discoveryTTL || now.Before(c.at) {
		repos, dropped, err := cfg.DiscoverReposReport()
		if err != nil {
			return nil, nil, err
		}
		c.key, c.at, c.repos, c.dropped = key, now, repos, dropped
	}
	return slices.Clone(c.repos), slices.Clone(c.dropped), nil
}

// discoveryKey names the settings a walk depends on: the dirs, the
// index.hosts allowlist and the exclude list, with "~" expanded as the walk
// and the exclude match expand it. A config that changes any of them, or a
// HOME that moves a "~" path, misses the cache.
func discoveryKey(cfg *config.Config) string {
	expand := func(paths []string) []string {
		out := make([]string, len(paths))
		for i, p := range paths {
			out[i] = repofind.ExpandHome(p)
		}
		return out
	}
	parts := [][]string{expand(cfg.Dirs), cfg.Index.Hosts, expand(cfg.Hooks.PostMerge.Exclude)}
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(strings.Join(p, "\x00"))
		b.WriteString("\x01")
	}
	return b.String()
}
