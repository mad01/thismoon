package boardconfig

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Command is a command a panel starts. The file gives it as a list, an argv
// started as is with no shell, or as a string, a shell line started with
// sh -c. Exactly one of Args and Line is set.
type Command struct {
	// Args is the argv the file gave as a list.
	Args []string
	// Line is the shell line the file gave as a string.
	Line string
}

// Argv returns the argv to start: Args as given, or sh -c Line. It is nil
// for the zero Command.
func (c Command) Argv() []string {
	if c.Line != "" {
		return []string{"sh", "-c", c.Line}
	}
	return slices.Clone(c.Args)
}

// UnmarshalYAML sets c from a string, a shell line, or a list of strings, an
// argv. An empty line, an empty list or an empty program name is an error.
func (c *Command) UnmarshalYAML(n *yaml.Node) error {
	n = deref(n)
	if line, ok := scalar(n); ok {
		if strings.TrimSpace(line) == "" {
			return errors.New("want a shell line; got an empty string")
		}
		*c = Command{Line: line}
		return nil
	}
	if n.Kind != yaml.SequenceNode {
		return fmt.Errorf("want a shell line or an argv list; got %s", describe(n))
	}
	args, err := texts(n)
	if err != nil {
		return err
	}
	if len(args) == 0 || args[0] == "" {
		return errors.New("want an argv list that starts with a program name")
	}
	*c = Command{Args: args}
	return nil
}
