package mcptest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type noInput struct{}

type echoOutput struct {
	OK bool `json:"ok"`
}

func echo(context.Context, *mcp.CallToolRequest, noInput) (*mcp.CallToolResult, echoOutput, error) {
	return nil, echoOutput{OK: true}, nil
}

// stubServer returns a server advertising tools, each answered by echo.
func stubServer(tools ...*mcp.Tool) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "stub", Version: "test"}, nil)
	for _, tool := range tools {
		mcp.AddTool(s, tool, echo)
	}
	return s
}

// recordingTB stands in for the test VerifyToolAnnotations fails, so the
// failure it reports can be checked instead of failing this test.
type recordingTB struct {
	testing.TB
	failures []string
}

func (r *recordingTB) Errorf(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

func (r *recordingTB) Fatalf(format string, args ...any) {
	r.Errorf(format, args...)
}

func (r *recordingTB) Fatal(args ...any) {
	r.failures = append(r.failures, fmt.Sprint(args...))
}

// reported says whether any recorded failure contains want.
func (r *recordingTB) reported(want string) bool {
	return slices.ContainsFunc(r.failures, func(f string) bool { return strings.Contains(f, want) })
}

// TestVerifyToolAnnotations pins the helper's happy path: a read-only tool
// and an additive write, both with an explicit open-world hint, pass.
func TestVerifyToolAnnotations(t *testing.T) {
	s := stubServer(
		&mcp.Tool{
			Name:        "stub_read",
			Description: "Read something.",
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
		},
		&mcp.Tool{
			Name:        "stub_write",
			Description: "Append something.",
			Annotations: &mcp.ToolAnnotations{DestructiveHint: new(false), OpenWorldHint: new(false)},
		},
	)
	VerifyToolAnnotations(t, s)

	if got := len(ListTools(t, s)); got != 2 {
		t.Fatalf("ListTools: got %d tools, want 2", got)
	}
}

// TestVerifyToolAnnotationsFailsOnBadTool: each tool breaks one rule of the
// annotation contract, and the helper must fail the test with a message
// that names the tool and the rule.
func TestVerifyToolAnnotationsFailsOnBadTool(t *testing.T) {
	cases := []struct {
		name string
		tool *mcp.Tool
		want string
	}{
		{
			name: "name with a space",
			tool: &mcp.Tool{
				Name:        "stub read",
				Description: "Read something.",
				Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
			},
			want: `tool "stub read": name must match`,
		},
		{
			name: "no description",
			tool: &mcp.Tool{
				Name:        "stub_read",
				Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
			},
			want: `tool "stub_read": empty description`,
		},
		{
			name: "no annotations",
			tool: &mcp.Tool{Name: "stub_read", Description: "Read something."},
			want: `tool "stub_read": no annotations`,
		},
		{
			name: "open world left unset",
			tool: &mcp.Tool{
				Name:        "stub_read",
				Description: "Read something.",
				Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
			},
			want: `tool "stub_read": openWorldHint must be set explicitly`,
		},
		{
			name: "read-only tool claims destructive",
			tool: &mcp.Tool{
				Name:        "stub_read",
				Description: "Read something.",
				Annotations: &mcp.ToolAnnotations{
					ReadOnlyHint: true, DestructiveHint: new(false), OpenWorldHint: new(false),
				},
			},
			want: `tool "stub_read": read-only tool must not set destructiveHint`,
		},
		{
			name: "read-only tool claims idempotent",
			tool: &mcp.Tool{
				Name:        "stub_read",
				Description: "Read something.",
				Annotations: &mcp.ToolAnnotations{
					ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: new(false),
				},
			},
			want: `tool "stub_read": read-only tool must not set idempotentHint`,
		},
		{
			name: "writing tool leaves destructive unset",
			tool: &mcp.Tool{
				Name:        "stub_write",
				Description: "Append something.",
				Annotations: &mcp.ToolAnnotations{OpenWorldHint: new(false)},
			},
			want: `tool "stub_write": writing tool must set destructiveHint explicitly`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tb := &recordingTB{TB: t}
			VerifyToolAnnotations(tb, stubServer(tc.tool))
			if !tb.reported(tc.want) {
				t.Errorf("VerifyToolAnnotations failures = %q, want one containing %q",
					tb.failures, tc.want)
			}
		})
	}
}

// TestVerifyToolAnnotationsFailsOnNoTools: a server that advertises no tool
// has nothing to check, and the helper must fail rather than pass it.
func TestVerifyToolAnnotationsFailsOnNoTools(t *testing.T) {
	tb := &recordingTB{TB: t}
	VerifyToolAnnotations(tb, stubServer())
	if want := "server advertises no tools"; !tb.reported(want) {
		t.Errorf("VerifyToolAnnotations failures = %q, want one containing %q", tb.failures, want)
	}
}
