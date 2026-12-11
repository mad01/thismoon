package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mad01/thismoon/tools/cards/internal/board"
	"github.com/mad01/thismoon/tools/cards/internal/boardconfig"
)

func TestEventArgv(t *testing.T) {
	tests := []struct {
		name string
		cmd  boardconfig.Command
		id   string
		want []string
	}{
		{
			name: "a list gets the id where it says {id}",
			cmd:  boardconfig.Command{Args: []string{"gh", "pr", "view", "{id}", "--repo={id}"}},
			id:   "42",
			want: []string{"gh", "pr", "view", "42", "--repo=42"},
		},
		{
			name: "a list without {id} is left as it is",
			cmd:  boardconfig.Command{Args: []string{"sync.sh"}},
			id:   "42",
			want: []string{"sync.sh"},
		},
		{
			name: "a shell line gets the id as $1 and is not rewritten",
			cmd:  boardconfig.Command{Line: `open "$1" {id}`},
			id:   "x; touch pwned",
			want: []string{"sh", "-c", `open "$1" {id}`, "cards", "x; touch pwned"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := eventArgv(board.Event{Command: tt.cmd, ID: tt.id})
			if !slices.Equal(got, tt.want) {
				t.Errorf("eventArgv = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestLauncherRunStartsInTheBoardFolderWithTheIDSet(t *testing.T) {
	dir := t.TempDir()
	l := &launcher{dir: dir}
	ev := board.Event{
		Command: boardconfig.Command{Line: `echo "$1 $CARDS_ID $CARDS_ACTION" > out.txt`},
		Action:  "ignore",
		ID:      "pr 7",
	}
	if err := l.Run(ev); err != nil {
		t.Fatalf("Run: %v", err)
	}
	out := filepath.Join(dir, "out.txt")
	deadline := time.Now().Add(5 * time.Second)
	for {
		b, err := os.ReadFile(out)
		if err == nil && strings.TrimSpace(string(b)) == "pr 7 pr 7 ignore" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("out.txt = %q, %v; want the id twice and the action", b, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestLauncherRunReportsACommandItCannotStart(t *testing.T) {
	l := &launcher{dir: t.TempDir()}
	err := l.Run(board.Event{Command: boardconfig.Command{Args: []string{"no-such-program-xyz"}}})
	if err == nil || !strings.Contains(err.Error(), "no-such-program-xyz") {
		t.Errorf("Run = %v, want an error that names the program", err)
	}
}

func TestLauncherPopupLeavesTheTerminalToTheProgram(t *testing.T) {
	dir := t.TempDir()
	cmd := (&launcher{dir: dir}).Popup(board.Event{
		Command: boardconfig.Command{Args: []string{"less", "{id}"}},
		Action:  "view",
		ID:      "notes.md",
	})
	if cmd.Dir != dir || cmd.Stdin != nil || cmd.Stdout != nil || cmd.Process != nil ||
		!slices.Equal(cmd.Args, []string{"less", "notes.md"}) ||
		!slices.Contains(cmd.Env, "CARDS_ID=notes.md") ||
		!slices.Contains(cmd.Env, "CARDS_ACTION=view") {
		t.Errorf("Popup = %+v, want less notes.md in %s, not started, no input or output", cmd, dir)
	}
}
