package limit

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/mad01/thismoon/services/flows/internal/atomicfile"
)

// window is one fixed window: it opened at Start and has counted Used
// tries. The zero window is no open window.
type window struct {
	Start time.Time `json:"start"`
	Used  int       `json:"used"`
}

// at returns w as it stands at now under per: w while it runs, else the
// zero window, since a window that has ended resets.
func (w window) at(now time.Time, per time.Duration) window {
	if w.Used > 0 && now.Before(w.end(per)) {
		return w
	}
	return window{}
}

// end returns when w ends under per.
func (w window) end(per time.Duration) time.Time { return w.Start.Add(per) }

// count returns w with one more try, opening it at now when none is open.
func (w window) count(now time.Time) window {
	if w.Used == 0 {
		return window{Start: now, Used: 1}
	}
	w.Used++
	return w
}

// counts is the state file:
// {"global":{"start":...,"used":N},"workflows":{"demo":{"start":...,"used":N}}}.
type counts struct {
	Global    window            `json:"global,omitzero"`
	Workflows map[string]window `json:"workflows,omitempty"`
}

// load reads the counts saved at path. It creates the file's directory
// when it is missing and removes the temp files a crash mid-save left
// behind; with one writer per state dir (docs/adr/0037), no save is under
// way then.
func load(path string) (counts, error) {
	c := counts{Workflows: map[string]window{}}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return c, fmt.Errorf("limit: create state dir: %w", err)
	}
	if err := atomicfile.RemoveTemps(path); err != nil {
		return c, fmt.Errorf("limit: %w", err)
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, fmt.Errorf("limit: read %s: %w", path, err)
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return c, fmt.Errorf("limit: decode %s: %w", path, err)
	}
	if c.Workflows == nil {
		c.Workflows = map[string]window{}
	}
	valid := c.Global.valid()
	for _, w := range c.Workflows {
		valid = valid && w.valid()
	}
	if !valid {
		return c, fmt.Errorf(
			"limit: decode %s: a window needs a start and a used count of 0 or more",
			path,
		)
	}
	return c, nil
}

// valid reports whether w can be a saved window: no negative count, and a
// start once it counts a try.
func (w window) valid() bool {
	return w.Used >= 0 && (w.Used == 0 || !w.Start.IsZero())
}

// save writes c to path through atomicfile.Write.
func save(path string, c counts) error {
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return atomicfile.Write(path, append(data, '\n'))
}
