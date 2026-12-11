package cli

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mad01/thismoon/tools/cards/internal/boardconfig"
	"github.com/mad01/thismoon/tools/cards/internal/source"
)

func TestBoardRejectsAFileItCannotUseAsAUsageError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "board.yaml")
	if err := os.WriteFile(path, []byte("layout: {columns: [a]}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := runBoard(path)
	if !errors.Is(err, ErrUsage) || !errors.Is(err, boardconfig.ErrInvalid) {
		t.Errorf("runBoard = %v, want a usage error that wraps boardconfig.ErrInvalid", err)
	}
}

func TestBoardReportsAMissingFileAsAnError(t *testing.T) {
	err := runBoard(filepath.Join(t.TempDir(), "none.yaml"))
	if err == nil || errors.Is(err, ErrUsage) {
		t.Errorf("runBoard = %v, want an error that is not a usage error", err)
	}
}

func TestBoardWantsOneFile(t *testing.T) {
	for _, args := range [][]string{{"board"}, {"board", "a.yaml", "b.yaml"}} {
		c := root()
		c.SetArgs(args)
		if err := c.Execute(); !errors.Is(err, ErrUsage) {
			t.Errorf("cards %v = %v, want a usage error", args, err)
		}
	}
}

func TestSourceSpec(t *testing.T) {
	const file = `
layout: {columns: [a, b]}
panels:
  a: {show: list, input: {run: "ls | head"}}
  b: {show: feed, input: {follow: log.jsonl, last: 5, through: [jq, -c, .]}}
`
	dir := t.TempDir()
	cfg, err := boardconfig.Parse([]byte(file), dir)
	if err != nil {
		t.Fatal(err)
	}
	run := sourceSpec(cfg.Panels[0].Input, cfg.Dir)
	if want := []string{"sh", "-c", "ls | head"}; !slices.Equal(run.Run, want) || run.Dir != dir ||
		run.Follow != "" {
		t.Errorf("run spec = %+v, want Run %v in %s", run, want, dir)
	}
	if run.Refresh != nil || run.Restart != 0 {
		t.Errorf("run spec = %+v, want no refresh and no restart", run)
	}
	follow := sourceSpec(cfg.Panels[1].Input, cfg.Dir)
	want := source.Spec{
		Follow:  filepath.Join(dir, "log.jsonl"),
		Last:    5,
		Through: []string{"jq", "-c", "."},
		Dir:     dir,
	}
	if follow.Follow != want.Follow || follow.Last != want.Last ||
		!slices.Equal(follow.Through, want.Through) || follow.Dir != want.Dir || follow.Run != nil {
		t.Errorf("follow spec = %+v, want %+v", follow, want)
	}
}

func TestSourceSpecOfARefreshAndAStream(t *testing.T) {
	const file = `
layout: {columns: [a, b]}
panels:
  a:
    show: list
    input:
      run: [list.sh]
      refresh:
        - changed: [inbox.json, state/]
        - stream: "gh-events | cat"
        - every: 5m
      settle: 50ms
  b: {show: feed, input: {stream: [tail.sh, -f], restart: 5s}}
`
	dir := t.TempDir()
	cfg, err := boardconfig.Parse([]byte(file), dir)
	if err != nil {
		t.Fatal(err)
	}
	r := sourceSpec(cfg.Panels[0].Input, cfg.Dir).Refresh
	if r == nil {
		t.Fatal("run spec has no refresh")
	}
	changed := []string{filepath.Join(dir, "inbox.json"), filepath.Join(dir, "state")}
	if !slices.Equal(r.Changed, changed) || r.Every != 5*time.Minute ||
		r.Settle != 50*time.Millisecond || len(r.Streams) != 1 ||
		!slices.Equal(r.Streams[0], []string{"sh", "-c", "gh-events | cat"}) {
		t.Errorf("refresh = %+v, want changed %v, one sh stream, every 5m, settle 50ms", r, changed)
	}
	stream := sourceSpec(cfg.Panels[1].Input, cfg.Dir)
	if !slices.Equal(stream.Run, []string{"tail.sh", "-f"}) || stream.Restart != 5*time.Second ||
		stream.Refresh != nil || stream.Follow != "" {
		t.Errorf("stream spec = %+v, want Run tail.sh -f with restart 5s", stream)
	}
}
