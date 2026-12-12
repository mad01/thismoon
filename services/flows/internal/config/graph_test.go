package config_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/mad01/thismoon/services/flows/internal/config"
)

// TestGraph: each node says what starts its workflow, what it emits, which
// workflows each emitted kind starts or wakes, and which kinds it listens
// on that no workflow emits; nodes and lists come out sorted whatever the
// order of the config.
func TestGraph(t *testing.T) {
	wakes := func(kinds ...string) []config.Wake {
		var out []config.Wake
		for _, k := range kinds {
			out = append(out, config.Wake{Kind: k, Wait: "w", Tag: "root"})
		}
		return out
	}
	cfg := config.Config{Workflows: []config.Workflow{
		{Name: "tell", On: []string{"build.failed", "build.done", "build.done"}},
		{
			Name:       "build",
			On:         []string{"src.push"},
			Schedule:   config.Schedule{Kind: config.ScheduleDaily, Hour: 7, Minute: 30},
			Emit:       "build.done",
			EmitFailed: "build.failed",
		},
		{
			Name:  "join",
			On:    []string{"src.*"},
			Wakes: wakes("lint.done", "build.failed", "build.done"),
		},
		{Name: "audit", On: []string{"build.*"}, Emit: "audit.done"},
	}}
	order := slices.Clone(cfg.Workflows)

	got := config.Graph(cfg)

	consumers := func(k string) []config.Consumer {
		return []config.Consumer{
			{Kind: k, Workflow: "audit", Via: config.ViaOn},
			{Kind: k, Workflow: "join", Via: config.ViaWake},
			{Kind: k, Workflow: "tell", Via: config.ViaOn},
		}
	}
	want := []config.GraphNode{
		{Name: "audit", On: []string{"build.*"}, Emit: "audit.done"},
		{
			Name:       "build",
			On:         []string{"src.push"},
			Schedule:   "daily 07:30",
			Emit:       "build.done",
			EmitFailed: "build.failed",
			Consumers:  append(consumers("build.done"), consumers("build.failed")...),
			NoProducer: []string{"src.push"},
		},
		{
			Name:       "join",
			On:         []string{"src.*"},
			Wakes:      []string{"build.done", "build.failed", "lint.done"},
			NoProducer: []string{"lint.done", "src.*"},
		},
		{Name: "tell", On: []string{"build.done", "build.failed"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Graph =\n%+v\nwant\n%+v", got, want)
	}
	if !reflect.DeepEqual(cfg.Workflows, order) {
		t.Errorf("Graph changed the config's workflows to %+v", cfg.Workflows)
	}
}

// TestGraphEmitsOneKindForBoth: a workflow whose emit and emit_failed are
// one kind lists each consumer once.
func TestGraphEmitsOneKindForBoth(t *testing.T) {
	cfg := config.Config{Workflows: []config.Workflow{
		{Name: "a", Emit: "a.end", EmitFailed: "a.end"},
		{Name: "b", On: []string{"a.end"}},
	}}
	got := config.Graph(cfg)[0].Consumers
	want := []config.Consumer{{Kind: "a.end", Workflow: "b", Via: config.ViaOn}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Consumers of a = %+v, want %+v", got, want)
	}
}

func TestGraphEmpty(t *testing.T) {
	if got := config.Graph(config.Config{}); len(got) != 0 {
		t.Errorf("Graph of no workflows = %+v, want none", got)
	}
}
