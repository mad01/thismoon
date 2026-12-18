package cli

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/mad01/thismoon/tools/cards/internal/board"
	"github.com/mad01/thismoon/tools/cards/internal/boardconfig"
	"github.com/mad01/thismoon/tools/cards/internal/input"
	"github.com/mad01/thismoon/tools/cards/internal/source"
)

func TestEventArgv(t *testing.T) {
	ghView := boardconfig.Command{Args: []string{"gh", "pr", "view", "{id}"}}
	tests := []struct {
		name    string
		cmd     boardconfig.Command
		id      string
		want    []string
		refused bool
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
			name: "an id with a slash fills a whole argument",
			cmd:  ghView,
			id:   "acme/api#12",
			want: []string{"gh", "pr", "view", "acme/api#12"},
		},
		{name: "a long option as an argument is refused", cmd: ghView, id: "--web", refused: true},
		{name: "a short option as an argument is refused", cmd: ghView, id: "-x", refused: true},
		{name: "a lone dash as an argument is refused", cmd: ghView, id: "-", refused: true},
		{
			name:    "an option with a value as the whole argument is refused",
			cmd:     ghView,
			id:      "--repo=a/b",
			refused: true,
		},
		{
			name:    "an argument that starts with {id} refuses an id that starts with -",
			cmd:     boardconfig.Command{Args: []string{"less", "{id}.md"}},
			id:      "-x",
			refused: true,
		},
		{
			name: "an id after a prefix cannot start an option",
			cmd:  boardconfig.Command{Args: []string{"open", "pr-{id}", "--repo={id}"}},
			id:   "--web",
			want: []string{"open", "pr---web", "--repo=--web"},
		},
		{
			name: "a shell line gets the id as $1 and is not rewritten",
			cmd:  boardconfig.Command{Line: `open "$1" {id}`},
			id:   "x; touch pwned",
			want: []string{"sh", "-c", `open "$1" {id}`, "cards", "x; touch pwned"},
		},
		{
			name: "a shell line gets an id that starts with - as $1, not as an option of sh",
			cmd:  boardconfig.Command{Line: `open "$1"`},
			id:   "--web",
			want: []string{"sh", "-c", `open "$1"`, "cards", "--web"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := eventArgv(board.Event{Command: tt.cmd, ID: tt.id})
			if tt.refused {
				if !errors.Is(err, errOptionID) || got != nil ||
					!strings.Contains(err.Error(), strconv.Quote(tt.id)) {
					t.Errorf("eventArgv = %q, %v; want no argv, errOptionID and the id", got, err)
				}
				return
			}
			if err != nil || !slices.Equal(got, tt.want) {
				t.Errorf("eventArgv = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

// optionEvent is an event whose argv list would hand the card id to the
// program as an option.
var optionEvent = board.Event{
	Command: boardconfig.Command{Args: []string{"sh", "-c", ": >ran", "{id}"}},
	Action:  "view",
	ID:      "--web",
}

func TestLauncherRefusesAnIDThatWouldBeAnOption(t *testing.T) {
	dir := t.TempDir()
	l := &launcher{dir: dir}
	if err := l.Run(optionEvent); !errors.Is(err, errOptionID) {
		t.Errorf("Run = %v, want errOptionID", err)
	}
	if cmd, err := l.Popup(optionEvent); cmd != nil || !errors.Is(err, errOptionID) {
		t.Errorf("Popup = %v, %v; want no command and errOptionID", cmd, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ran exists or cannot be checked (%v), want nothing started", err)
	}
}

func TestLauncherPreviewShowsARefusalInItsPanel(t *testing.T) {
	got := make(chan tea.Msg, 1)
	l := &launcher{dir: t.TempDir()}
	l.previews[0] = source.NewPreview(func(msg tea.Msg) { got <- msg })
	t.Cleanup(l.previews[0].Close)
	l.Preview(0, optionEvent)
	select {
	case msg := <-got:
		text, ok := msg.(input.TextMsg)
		if !ok || text.Text != "" || !errors.Is(text.Err, errOptionID) {
			t.Errorf("panel got %#v, want a TextMsg with errOptionID and no text", msg)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the panel got nothing, want the refusal")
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
	cmd, err := (&launcher{dir: dir}).Popup(board.Event{
		Command: boardconfig.Command{Args: []string{"less", "{id}"}},
		Action:  "view",
		ID:      "notes.md",
	})
	if err != nil {
		t.Fatalf("Popup: %v", err)
	}
	if cmd.Dir != dir || cmd.Stdin != nil || cmd.Stdout != nil || cmd.Process != nil ||
		!slices.Equal(cmd.Args, []string{"less", "notes.md"}) ||
		!slices.Contains(cmd.Env, "CARDS_ID=notes.md") ||
		!slices.Contains(cmd.Env, "CARDS_ACTION=view") {
		t.Errorf("Popup = %+v, want less notes.md in %s, not started, no input or output", cmd, dir)
	}
}
