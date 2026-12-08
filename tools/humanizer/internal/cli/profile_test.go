package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mad01/thismoon/tools/humanizer/internal/mcpserver"
)

const (
	structuredPost = "../../testdata/layout/osv-scanner-vs-deps.md"
	plainPost      = "../../testdata/layout/backup-s3-arq.md"
)

// runProfileCmd executes the profile command and returns its stdout. The
// flags bind to package vars cobra does not reset between Execute calls, so
// the helper restores the defaults first.
func runProfileCmd(t *testing.T, args ...string) string {
	t.Helper()
	profileJSON, profileDiffAgainst, profileMarkdown = false, "", false
	var buf bytes.Buffer
	rootCmd.SetOut(&buf)
	rootCmd.SetArgs(append([]string{"profile"}, args...))
	t.Cleanup(func() {
		rootCmd.SetArgs(nil)
		rootCmd.SetOut(nil)
	})
	if err := rootCmd.Execute(); err != nil {
		t.Fatalf("profile %v: %v", args, err)
	}
	return buf.String()
}

func TestProfileCmdLayoutLine(t *testing.T) {
	out := runProfileCmd(t, "--markdown", structuredPost)
	if !strings.Contains(out, "  layout  headings=7 (") ||
		!strings.Contains(out, "list-lines=23 (") || !strings.Contains(out, "table-rows=21\n") {
		t.Errorf("markdown output lacks the layout line:\n%s", out)
	}
	if out := runProfileCmd(t, structuredPost); strings.Contains(out, "layout") {
		t.Errorf("plain output has a layout line:\n%s", out)
	}
}

// TestProfileCmdJSONMatchesMCP holds docs/adr/0057 for the markdown mode:
// the CLI --json object and the MCP tool result are the same object.
func TestProfileCmdJSONMatchesMCP(t *testing.T) {
	draft := readText(t, structuredPost)
	sample := readText(t, plainPost)
	tests := []struct {
		name    string
		cliArgs []string
		tool    string
		args    map[string]any
	}{
		{
			name:    "profile",
			cliArgs: []string{"--markdown", "--json", structuredPost},
			tool:    "humanizer_voice_profile",
			args:    map[string]any{"text": draft, "markdown": true},
		},
		{
			name:    "diff",
			cliArgs: []string{"--markdown", "--json", "--diff", plainPost, structuredPost},
			tool:    "humanizer_voice_diff",
			args:    map[string]any{"draft": draft, "sample": sample, "markdown": true},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var cli any
			if err := json.Unmarshal([]byte(runProfileCmd(t, tt.cliArgs...)), &cli); err != nil {
				t.Fatalf("decode CLI JSON: %v", err)
			}
			viaMCP := callTool(t, tt.tool, tt.args)
			if !reflect.DeepEqual(cli, viaMCP) {
				t.Errorf("CLI JSON and MCP result differ:\ncli: %v\nmcp: %v", cli, viaMCP)
			}
			if !strings.Contains(mustMarshal(t, viaMCP), `"layout":{`) {
				t.Errorf("MCP result has no layout")
			}
		})
	}
}

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	return string(data)
}

// callTool calls one humanizer tool over an in-memory MCP session and
// returns its structured result decoded as plain JSON values.
func callTool(t *testing.T, name string, args map[string]any) any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ss, err := mcpserver.New("test").Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("connect server: %v", err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "test"}, nil)
	cs, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("connect client: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil || res.IsError {
		t.Fatalf("call %s: err=%v result=%+v", name, err, res)
	}
	var out any
	if err := json.Unmarshal([]byte(mustMarshal(t, res.StructuredContent)), &out); err != nil {
		t.Fatalf("decode %s result: %v", name, err)
	}
	return out
}

func mustMarshal(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(data)
}
