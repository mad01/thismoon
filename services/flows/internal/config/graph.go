package config

import (
	"slices"
	"strings"
)

// GraphNode is one workflow of the graph Graph returns: what starts it,
// what it emits, and which workflows each kind it emits starts or wakes.
// Every list is sorted and holds each value once.
type GraphNode struct {
	Name       string
	On         []string   // its on entries: exact kinds, and prefixes ending ".*"
	Schedule   string     // its schedule's Spec, such as "daily 07:30"; empty for none
	Wakes      []string   // the kinds its wakes name
	Emit       string     // the kind a completed run emits, or empty
	EmitFailed string     // the kind a run emits when a step fails for good, or empty
	Consumers  []Consumer // what Emit and EmitFailed start or wake; by kind, workflow, via
	// NoProducer holds the On entries and Wakes kinds that no workflow of
	// the config emits. It is a hint, not an error: a producer outside
	// flows may send them.
	NoProducer []string
}

// Via says how an emitted kind reaches a workflow.
type Via string

// The ways an emitted kind reaches a workflow.
const (
	ViaOn   Via = "on"   // an on entry of the workflow matches the kind: it starts a run
	ViaWake Via = "wake" // a wake of the workflow names the kind: it wakes a run
)

// Consumer is one workflow that a kind a workflow emits starts or wakes.
type Consumer struct {
	Kind     string // the emitted kind
	Workflow string // the workflow it reaches
	Via      Via
}

// Graph returns how the workflows of cfg start and wake each other through
// the kinds they emit, one node per workflow, by name. It holds only what
// cfg declares: a producer outside flows, such as a watcher that posts
// with `events emit`, is not in it. Graph is pure: the same cfg gives the
// same graph.
func Graph(cfg Config) []GraphNode {
	return graphOf(cfg.Workflows)
}

// graphOf builds the graph of flows. Load uses it for the ring check before
// it has a Config.
func graphOf(flows []Workflow) []GraphNode {
	flows = slices.SortedFunc(slices.Values(flows), func(a, b Workflow) int {
		return strings.Compare(a.Name, b.Name)
	})
	emitted := emittedKinds(flows)
	nodes := make([]GraphNode, 0, len(flows))
	for _, wf := range flows {
		n := GraphNode{
			Name:       wf.Name,
			On:         sortedSet(wf.On),
			Schedule:   wf.Schedule.Spec(),
			Wakes:      sortedSet(wakeKinds(wf)),
			Emit:       wf.Emit,
			EmitFailed: wf.EmitFailed,
		}
		for _, k := range sortedSet(nonEmpty(wf.Emit, wf.EmitFailed)) {
			n.Consumers = append(n.Consumers, consumersOf(k, flows)...)
		}
		n.NoProducer = noProducer(n, emitted)
		nodes = append(nodes, n)
	}
	return nodes
}

// consumersOf returns the workflows of flows, which are in name order, that
// the kind k starts or wakes: by workflow, a start before a wake.
func consumersOf(k string, flows []Workflow) []Consumer {
	var out []Consumer
	for _, wf := range flows {
		if wf.StartsOn(k) {
			out = append(out, Consumer{Kind: k, Workflow: wf.Name, Via: ViaOn})
		}
		if slices.Contains(wakeKinds(wf), k) {
			out = append(out, Consumer{Kind: k, Workflow: wf.Name, Via: ViaWake})
		}
	}
	return out
}

// noProducer returns the On entries and Wakes kinds of n that no kind in
// emitted matches, sorted.
func noProducer(n GraphNode, emitted []string) []string {
	var out []string
	for _, pattern := range n.On {
		if !slices.ContainsFunc(emitted, func(k string) bool { return kindMatches(pattern, k) }) {
			out = append(out, pattern)
		}
	}
	for _, k := range n.Wakes {
		if !slices.Contains(emitted, k) {
			out = append(out, k)
		}
	}
	return sortedSet(out)
}

// emittedKinds returns every kind a workflow of flows emits.
func emittedKinds(flows []Workflow) []string {
	var kinds []string
	for _, wf := range flows {
		kinds = append(kinds, nonEmpty(wf.Emit, wf.EmitFailed)...)
	}
	return kinds
}

// wakeKinds returns the kinds the wakes of wf name, in wake order.
func wakeKinds(wf Workflow) []string {
	kinds := make([]string, 0, len(wf.Wakes))
	for _, w := range wf.Wakes {
		kinds = append(kinds, w.Kind)
	}
	return kinds
}

// nonEmpty returns the values of ss that are not empty.
func nonEmpty(ss ...string) []string {
	return slices.DeleteFunc(ss, func(s string) bool { return s == "" })
}

// sortedSet returns ss sorted with each value once, as a new slice; nil
// when ss is empty.
func sortedSet(ss []string) []string {
	return slices.Compact(slices.Sorted(slices.Values(ss)))
}
