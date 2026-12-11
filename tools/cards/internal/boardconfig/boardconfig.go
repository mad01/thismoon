// Package boardconfig loads and checks the file of cards board: one split of
// two panels, side by side or stacked. A list or feed panel shows the cards
// its own input sends. Such an input runs a command, once or again on its
// refresh triggers; follows a file; or streams a command that keeps running.
// A text panel shows the output of a command run for the card under the
// cursor of the list panel beside it, and run again when that cursor moves.
// A list panel may also name events, which the emit actions of its cards
// call for: each starts a command in the background or as a full-screen
// popup. The loader applies every default, so a caller reads final values.
// It starts nothing: it records the file's directory, where the caller
// starts the panels' commands.
package boardconfig

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/mad01/thismoon/tools/cards/internal/feedview"
	"github.com/mad01/thismoon/tools/cards/internal/order"
	"github.com/mad01/thismoon/tools/cards/internal/render"
)

// ErrInvalid marks a board file cards cannot use: not YAML, an unknown key,
// a missing or wrong value. Its message names the line and the keys at
// fault, as in "line 12: panels.events.input: set one of run, follow and
// stream".
var ErrInvalid = errors.New("boardconfig: invalid board file")

// Config is a board file, checked, with every default applied.
type Config struct {
	// Title is the board's title, sanitized for drawing; empty when the
	// file sets none.
	Title string
	// Split is how the two panels share the screen.
	Split Split
	// First is the share of the split the first panel takes, in whole
	// percent from 10 to 90. The file's default is 50.
	First int
	// Panels holds the two panels in layout order: left then right for
	// Columns, top then bottom for Rows.
	Panels [2]Panel
	// Dir is the absolute directory the file is in. The panels' commands
	// start there, and a relative follow or changed path is already resolved
	// against it.
	Dir string
}

// Split is the direction of a board's split.
type Split int

const (
	// Columns puts the panels side by side, the first on the left.
	Columns Split = iota
	// Rows stacks the panels, the first on top.
	Rows
)

// String returns the layout key that sets the split: columns or rows.
func (s Split) String() string {
	if s == Rows {
		return "rows"
	}
	return "columns"
}

// Panel is one panel of a board: a view of the cards its input sends, or for
// a text panel, of the output of its command.
type Panel struct {
	// Name is the panel's key under panels, as written. It is not
	// sanitized: draw Title.
	Name string
	// Title is the panel's title, sanitized for drawing: the file's title,
	// or the name when the file sets none.
	Title string
	// Show is the view the panel draws.
	Show Show
	// Style is how the panel draws its cards, every field final.
	Style Style
	// Max is how many entries a feed panel keeps, at least 1; the file's
	// default is feedstore.DefaultMax. It is 0 for a list or text panel.
	Max int
	// Input is where the panel's cards or text come from.
	Input Input
	// On holds the panel's events by name, the name a card's emit action
	// gives. It is nil when the file sets none, and always for a feed or
	// text panel.
	On map[string]Event
}

// Event is what a list panel starts when a card's emit action names it.
// Exactly one of Run and Popup is set.
type Event struct {
	// Run is the command started in the background, the board staying on
	// screen.
	Run *Command
	// Popup is the command given the full screen; the board comes back when
	// it ends.
	Popup *Command
}

// Show is the view a panel draws. The zero Show is ShowList.
type Show int

const (
	// ShowList draws the cards as cards list does: a picker.
	ShowList Show = iota
	// ShowFeed draws them as cards feed does: a log that follows its newest
	// entry.
	ShowFeed
	// ShowText draws the output of a command run for the card under the
	// cursor of the list panel beside it, and run again when that cursor
	// moves.
	ShowText
)

var showNames = [...]string{ShowList: "list", ShowFeed: "feed", ShowText: "text"}

// String returns the name the file uses. A Show outside the constants is
// list.
func (s Show) String() string {
	if s < 0 || int(s) >= len(showNames) {
		return showNames[ShowList]
	}
	return showNames[s]
}

// UnmarshalText sets s from its name, and leaves s as it was on an error.
func (s *Show) UnmarshalText(text []byte) error {
	i := slices.Index(showNames[:], string(text))
	if i < 0 {
		return fmt.Errorf("boardconfig: show %q is not one of %s",
			text, strings.Join(showNames[:], ", "))
	}
	*s = Show(i)
	return nil
}

// Style is how a panel draws its cards. A text panel takes Border only; its
// other fields hold their zero values.
type Style struct {
	// Card sets the cards apart. The file's default is that of the mode
	// the panel shows: render.CardSpace for a list, render.CardNone for a
	// feed.
	Card render.CardStyle
	// Newest is the end new cards go to.
	Newest order.Newest
	// WrapLast gives a card's last line a second row when it is too wide.
	WrapLast bool
	// Rank shows the best match first while the filter holds text. A list
	// panel only.
	Rank bool
	// Clock is the form of a feed panel's time column. A feed panel only.
	Clock feedview.Clock
	// Border is the frame drawn around the panel. The file's default is
	// BorderLine.
	Border Border
}

// Border is the frame drawn around a panel. The zero Border is BorderNone.
type Border int

const (
	// BorderNone draws no frame.
	BorderNone Border = iota
	// BorderLine draws a frame of straight lines with square corners.
	BorderLine
	// BorderRounded draws a frame of straight lines with rounded corners.
	BorderRounded
)

var borderNames = [...]string{BorderNone: "none", BorderLine: "line", BorderRounded: "rounded"}

// String returns the name the file uses. A Border outside the constants is
// none.
func (b Border) String() string {
	if b < 0 || int(b) >= len(borderNames) {
		return borderNames[BorderNone]
	}
	return borderNames[b]
}

// UnmarshalText sets b from its name, and leaves b as it was on an error.
func (b *Border) UnmarshalText(text []byte) error {
	i := slices.Index(borderNames[:], string(text))
	if i < 0 {
		return fmt.Errorf("boardconfig: border %q is not one of %s",
			text, strings.Join(borderNames[:], ", "))
	}
	*b = Border(i)
	return nil
}

// Input is where a panel's cards or text come from. For a list or feed
// panel, exactly one of Run, Follow and Stream is set. For a text panel, Run
// and Cursor are set and nothing else.
type Input struct {
	// Run is the command whose stdout feeds the panel. For a text panel it
	// runs for the card under the cursor of the panel Cursor names, and
	// again when that cursor moves.
	Run *Command
	// Cursor is the list panel whose cursor card a text panel shows. It is
	// nil unless the panel is a text panel.
	Cursor *Cursor
	// Refresh is when to run Run again; nil runs it once. It is set only
	// with Run.
	Refresh *Refresh
	// Follow is the file whose lines feed the panel.
	Follow *Follow
	// Stream is the command that keeps running, each line it prints a card
	// message for the panel.
	Stream *Stream
}

// Cursor is the panel a text panel follows: the panel shows the card under
// that panel's cursor.
type Cursor struct {
	// Panel is the index in Config.Panels of the list panel whose cursor
	// card the text panel shows.
	Panel int
}

// Refresh is when a run input runs its command again: on any of its
// triggers, a burst of them within Settle giving one run. It holds at least
// one trigger.
type Refresh struct {
	// Changed are the absolute paths of the files and folders whose changes
	// trigger a run, in file order without duplicates.
	Changed []string
	// Streams are commands that keep running, each line one prints a
	// trigger.
	Streams []Command
	// Every is the time between timed runs; 0 sets no timer.
	Every time.Duration
	// Settle is how long a burst of triggers is gathered into one run, from
	// 0 to 10s. The file's default is 200ms.
	Settle time.Duration
}

// Stream is a command a panel keeps running, each line it prints a card
// message.
type Stream struct {
	// Command is the command to start.
	Command Command
	// Restart is how long after the command ends to start it again; 0
	// leaves it ended.
	Restart time.Duration
}

// Follow is a file a panel tails.
type Follow struct {
	// Path is the file's absolute path.
	Path string
	// Last is how many lines of the existing file to start with; the file's
	// default is 0, the new lines only.
	Last int
	// Through is the command the followed lines are piped through before
	// they reach the panel; nil pipes them straight in.
	Through *Command
}

// Load reads and checks the board file at path. A file that cannot be read
// returns the read error; a file cards cannot use returns an error that
// wraps ErrInvalid and names the file.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("boardconfig: %w", err)
	}
	dir, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return Config{}, fmt.Errorf("boardconfig: %w", err)
	}
	cfg, err := parse(data, dir)
	if err != nil {
		return Config{}, fmt.Errorf("%w: %s: %w", ErrInvalid, path, err)
	}
	return cfg, nil
}

// Parse checks the board file data as if it were in dir, which should be
// absolute: relative follow and changed paths resolve against it, and it
// becomes Config.Dir. A leading ~/ in such a path expands to the home
// directory.
// Every error wraps ErrInvalid.
func Parse(data []byte, dir string) (Config, error) {
	cfg, err := parse(data, dir)
	if err != nil {
		return Config{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return cfg, nil
}
