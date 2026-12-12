package feed

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/mad01/thismoon/services/flows/internal/atomicfile"
)

// cursorFile is the saved cursor: {"after":"<event id>"}. After is a
// pointer so a file without it is refused, not read as the start of the
// feed.
type cursorFile struct {
	After *string `json:"after"`
}

// loadCursor reads the cursor saved at path, after removing the temp files
// a crash mid-save left beside it. found is false when there is no file.
// A file that cannot be read or decoded, has no "after", or holds "head"
// is an error: falling back to the head would skip events, and falling
// back to the start would replay the kept week of them.
func loadCursor(path string) (after string, found bool, err error) {
	if err := atomicfile.RemoveTemps(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", false, fmt.Errorf("feed: cursor %s: %w", path, err)
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("feed: read cursor: %w", err)
	}
	var c cursorFile
	if err := json.Unmarshal(data, &c); err != nil {
		return "", false, fmt.Errorf("feed: decode cursor %s: %w", path, err)
	}
	if c.After == nil {
		return "", false, fmt.Errorf(`feed: cursor %s has no "after"`, path)
	}
	if *c.After == head {
		return "", false, fmt.Errorf(`feed: cursor %s holds %q, not an event id`, path, head)
	}
	return *c.After, true, nil
}

// saveCursor saves after as the cursor at path.
func saveCursor(path, after string) error {
	data, err := json.Marshal(cursorFile{After: &after})
	if err != nil {
		return fmt.Errorf("feed: encode cursor: %w", err)
	}
	if err := atomicfile.Write(path, append(data, '\n')); err != nil {
		return fmt.Errorf("feed: save cursor: %w", err)
	}
	return nil
}
