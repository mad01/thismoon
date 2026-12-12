package config

import (
	"fmt"
	"slices"
	"strings"
)

// checkRings refuses workflows that start each other in a ring: W emits a
// kind that starts V, V emits one that starts W, and so on. Each run of
// the ring would start the next without end, each a real command run,
// until the run ids outgrow their 128 characters. Both kinds a workflow
// emits are edges: a run that fails starts the next as surely as one that
// completes. A wake starts no run, so it is no edge. A workflow that starts
// itself is refused by checkEmit, so this looks at rings of two or more.
// nodes is in name order, so the errors are too.
func checkRings(nodes []GraphNode) []error {
	byName := make(map[string]GraphNode, len(nodes))
	for _, n := range nodes {
		byName[n.Name] = n
	}
	const (
		unseen = iota
		onPath
		done
	)
	mark := map[string]int{}
	var (
		path []string
		errs []error
	)
	var visit func(name string)
	visit = func(name string) {
		mark[name] = onPath
		path = append(path, name)
		for _, next := range startedBy(byName[name]) {
			switch mark[next] {
			case onPath:
				errs = append(errs, ringError(byName, path[slices.Index(path, next):]))
			case unseen:
				visit(next)
			}
		}
		path = path[:len(path)-1]
		mark[name] = done
	}
	for _, n := range nodes {
		if mark[n.Name] == unseen {
			visit(n.Name)
		}
	}
	return errs
}

// startedBy returns the names of the other workflows that a kind n emits
// starts, in name order, each once.
func startedBy(n GraphNode) []string {
	var names []string
	for _, c := range n.Consumers {
		if c.Via == ViaOn && c.Workflow != n.Name {
			names = append(names, c.Workflow)
		}
	}
	return sortedSet(names)
}

// ringError names the workflows of ring, in order, and each kind a
// workflow emits that starts the next.
func ringError(byName map[string]GraphNode, ring []string) error {
	var hops []string
	for i, name := range ring {
		next := ring[(i+1)%len(ring)]
		for _, c := range byName[name].Consumers {
			if c.Via == ViaOn && c.Workflow == next {
				hops = append(hops, hop(byName[name], c))
			}
		}
	}
	return fmt.Errorf("workflows %s start each other without end: %s; "+
		"emit a kind that none of them starts on",
		strings.Join(ring, ", "), strings.Join(hops, "; "))
}

// hop says how n starts the workflow of c: by the kind it emits when a run
// completes, or by the one it emits when a run fails.
func hop(n GraphNode, c Consumer) string {
	when := ""
	if c.Kind != n.Emit {
		when = " when a run fails"
	}
	return fmt.Sprintf("%s emits %q%s, which starts %s", n.Name, c.Kind, when, c.Workflow)
}
