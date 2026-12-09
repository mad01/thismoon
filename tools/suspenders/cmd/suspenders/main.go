package main

import (
	"fmt"
	"os"

	"github.com/mad01/thismoon/kit/secretscan"
	"github.com/mad01/thismoon/tools/suspenders/cmd/suspenders/commands"
)

func main() {
	if err := commands.Execute(); err != nil {
		if commands.IsFindingsError(err) {
			os.Exit(1)
		}
		// An error can name a file from the repo or quote a value from its
		// .suspenders.yaml, so it prints in TermSafe form.
		fmt.Fprintln(os.Stderr, secretscan.TermSafe(err.Error()))
		os.Exit(2)
	}
}
