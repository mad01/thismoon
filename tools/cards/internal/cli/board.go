package cli

import (
	"context"
	"errors"
	"fmt"
	"sync"

	tea "charm.land/bubbletea/v2"
	"github.com/spf13/cobra"

	"github.com/mad01/thismoon/tools/cards/internal/board"
	"github.com/mad01/thismoon/tools/cards/internal/boardconfig"
	"github.com/mad01/thismoon/tools/cards/internal/listview"
	"github.com/mad01/thismoon/tools/cards/internal/source"
)

func boardCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "board FILE",
		Short: "Show two panels of cards side by side or stacked, as a YAML file sets them",
		Long: `Read a board file and show its two panels in one split. Each panel is a
list or a feed, as cards list and cards feed draw them, with a title, a
frame and an input of its own: a command cards runs, or a file it follows.
Nothing is piped in.

Tab moves the keys to the other panel, and each panel keeps its own filter
and cursor. Every other key works as in the panel's mode. Ctrl+c cancels,
which exits with status 130.

A board file:

  layout:
    columns: [todo, log]      # or rows: [todo, log], stacked
    first: 40%                # share of the first panel, default 50%
  panels:
    todo:
      title: TO DO
      show: list
      style: {card: line, border: rounded}
      input:
        run: [./todo-cards.sh]            # a list runs as it is
    log:
      show: feed
      input:
        follow: build.jsonl               # read as tail -F does
        last: 50
        through: "jq -c -f card.jq"       # a string runs through sh -c

A command starts in the board file's folder, and a relative follow path
starts there too. cards docs lists every key.`,
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 {
				return fmt.Errorf("%w: want one board file, got %d arguments", ErrUsage, len(args))
			}
			return nil
		},
		RunE: func(_ *cobra.Command, args []string) error { return runBoard(args[0]) },
	}
}

// runBoard runs board mode on the board file at path until the user quits.
// A file cards cannot use is a usage error.
func runBoard(path string) error {
	cfg, err := boardconfig.Load(path)
	if errors.Is(err, boardconfig.ErrInvalid) {
		return fmt.Errorf("%w: %w", ErrUsage, err)
	}
	if err != nil {
		return fmt.Errorf("board: %w", err)
	}
	model := board.New(cfg, listview.ProcessStarter{})
	if err := runProgram(model, func(send func(tea.Msg)) func() { return startSources(cfg, send) }); err != nil {
		return fmt.Errorf("board: %w", err)
	}
	return nil
}

// startSources starts the input of each panel of cfg, each sending to its
// panel through send. The stop it returns ends the inputs and waits for
// them, so no command a panel started outlives the board.
func startSources(cfg boardconfig.Config, send func(tea.Msg)) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for i, p := range cfg.Panels {
		spec := sourceSpec(p.Input, cfg.Dir)
		wg.Go(func() {
			// Start reports its error in the input.EndMsg it sends last,
			// which the panel shows in its footer.
			_ = source.Start(
				ctx,
				spec,
				func(msg tea.Msg) { send(board.PanelMsg{Panel: i, Msg: msg}) },
			)
		})
	}
	return func() {
		cancel()
		wg.Wait()
	}
}

// sourceSpec maps a panel's input in the board file to what source starts,
// with dir as the folder commands start in.
func sourceSpec(in boardconfig.Input, dir string) source.Spec {
	spec := source.Spec{Dir: dir}
	if in.Run != nil {
		spec.Run = in.Run.Argv()
		return spec
	}
	spec.Follow, spec.Last = in.Follow.Path, in.Follow.Last
	if in.Follow.Through != nil {
		spec.Through = in.Follow.Through.Argv()
	}
	return spec
}
