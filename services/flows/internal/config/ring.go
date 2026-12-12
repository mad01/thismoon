package config

import (
	"fmt"
	"slices"
	"strings"
)

// checkRings refuses workflows that start each other in a ring: W emits a
// kind that starts V, V emits one that starts W, and so on. Each run of
// the ring would start the next without end, each a real command run,
// until the run ids outgrow their 128 characters. A workflow that starts
// itself is refused by checkKinds, so this looks at rings of two or more.
// flows is in name order, so the errors are too.
func checkRings(flows []Workflow) []error {
	byName := make(map[string]Workflow, len(flows))
	for _, wf := range flows {
		byName[wf.Name] = wf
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
		for _, next := range startedBy(byName[name], flows) {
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
	for _, wf := range flows {
		if mark[wf.Name] == unseen {
			visit(wf.Name)
		}
	}
	return errs
}

// startedBy returns the names of the other workflows in flows that the
// kind wf emits starts, in name order.
func startedBy(wf Workflow, flows []Workflow) []string {
	if wf.Emit == "" {
		return nil
	}
	var names []string
	for _, other := range flows {
		if other.Name != wf.Name && other.StartsOn(wf.Emit) {
			names = append(names, other.Name)
		}
	}
	return names
}

// ringError names the workflows of ring, in order, and the kind each
// emits that starts the next.
func ringError(byName map[string]Workflow, ring []string) error {
	hops := make([]string, len(ring))
	for i, name := range ring {
		next := ring[(i+1)%len(ring)]
		hops[i] = fmt.Sprintf("%s emits %q, which starts %s", name, byName[name].Emit, next)
	}
	return fmt.Errorf("workflows %s start each other without end: %s; "+
		"emit a kind that none of them starts on",
		strings.Join(ring, ", "), strings.Join(hops, "; "))
}
