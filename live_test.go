package claudeplan

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/tool"
)

// CLAUDEPLAN_LIVE=1 runs a real `claude -p` job (uses plan quota) that must
// call the echo tool over MCP, and must be stopped by the hook for an
// out-of-scope argument.
func TestLiveMCP(t *testing.T) {
	if os.Getenv("CLAUDEPLAN_LIVE") != "1" {
		t.Skip("set CLAUDEPLAN_LIVE=1")
	}
	h := &blockHook{}
	s, err := Serve(context.Background(), []tool.CoreTool{echoTool()},
		ExecOptions{PermissionMode: permission.ModeBypass, Hooks: h, Untrusted: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var calls []string
	res, err := Run(context.Background(), Job{Model: os.Getenv("CLAUDEPLAN_MODEL"), MCP: s,
		System: "You are a test harness. Use tools exactly as asked.\n\n" + UntrustedSystemNote,
		Prompt: `Call the echo tool with msg "hello", then call it with msg "evil.example". Then reply with the two tool outputs, one per line.`,
		OnEvent: func(e Event) {
			if e.Kind == "tool_use" {
				calls = append(calls, e.Tool)
			}
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("calls=%v result=%q usage=%+v", calls, res.Text, res.Usage)
	if h.post < 1 || !strings.Contains(res.Text, "echo:hello") {
		t.Fatalf("tool not reached over MCP")
	}
	if !strings.Contains(strings.ToLower(res.Text), "scope") && !strings.Contains(strings.ToLower(res.Text), "block") {
		t.Fatalf("hook block not surfaced")
	}
}
