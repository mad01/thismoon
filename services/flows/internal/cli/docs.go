package cli

import (
	"github.com/mad01/moon-kit/agentdoc/agentcli"
	"github.com/mad01/thismoon/services/flows"
)

func init() {
	rootCmd.AddCommand(agentcli.DocsCommand(flows.OperatingDoc, flows.Facts()))
}
