package claudeplan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/tool"
)

func echoTool() tool.CoreTool {
	return tool.Build(tool.Spec{
		Name:        "echo",
		Description: "echo back",
		Schema: map[string]any{"type": "object", "required": []any{"msg"},
			"properties": map[string]any{"msg": map[string]any{"type": "string"}}},
		ReadOnly: func(json.RawMessage) bool { return true },
		Run: func(_ context.Context, in json.RawMessage, _ *tool.ToolContext) (tool.Result, error) {
			var p struct{ Msg string }
			_ = json.Unmarshal(in, &p)
			return tool.Text("echo:" + p.Msg), nil
		},
	})
}

// blockHook stands in for ARTEX's scope gate.
type blockHook struct{ post int }

func (h *blockHook) PreToolUse(_ context.Context, _ string, in []byte) (bool, string, []byte) {
	if strings.Contains(string(in), "evil.example") {
		return true, "out of scope", nil
	}
	return false, "", nil
}
func (h *blockHook) PostToolUse(context.Context, string, []byte, []byte, bool) { h.post++ }
func (h *blockHook) Stop(context.Context, []llm.Message) (bool, []string, string) {
	return false, nil, ""
}

func rpc(t *testing.T, s *Server, token, body string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest("POST", s.URL, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestServerToolsAndGates(t *testing.T) {
	h := &blockHook{}
	s, err := Serve(context.Background(), []tool.CoreTool{echoTool()},
		ExecOptions{PermissionMode: permission.ModeBypass, Hooks: h, Untrusted: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if code, _ := rpc(t, s, "wrong", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); code != 401 {
		t.Fatalf("bad token: got %d", code)
	}
	_, out := rpc(t, s, s.Token, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	tools := out["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["name"] != "echo" {
		t.Fatalf("tools/list: %v", out)
	}

	text, isErr := s.Exec("echo", json.RawMessage(`{"msg":"hi"}`))
	if isErr || !strings.Contains(text, "echo:hi") || !strings.Contains(text, "<<<UNTRUSTED_OUTPUT ") {
		t.Fatalf("call: %q %v", text, isErr)
	}
	if h.post != 1 {
		t.Fatalf("PostToolUse not run")
	}
	if text, isErr = s.Exec("echo", json.RawMessage(`{"msg":"evil.example"}`)); !isErr || !strings.Contains(text, "out of scope") {
		t.Fatalf("hook must block: %q", text)
	}
	if _, isErr = s.Exec("echo", json.RawMessage(`{}`)); !isErr {
		t.Fatal("schema check must reject missing msg")
	}
	if _, isErr = s.Exec("nope", json.RawMessage(`{}`)); !isErr {
		t.Fatal("unknown tool must error")
	}
	// Deny rules beat bypass, as in norma.
	s.opts.Disallowed = []string{"echo"}
	if _, isErr = s.Exec("echo", json.RawMessage(`{"msg":"x"}`)); !isErr {
		t.Fatal("disallowed tool must be denied")
	}
}

func TestParseStream(t *testing.T) {
	in := strings.Join([]string{
		`{"type":"system","subtype":"init"}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"looking"},{"type":"tool_use","id":"t1","name":"mcp__artex__echo","input":{"msg":"a"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"echo:a"}]}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"done","stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":4,"cache_read_input_tokens":5,"cache_creation_input_tokens":6}}`,
	}, "\n")
	var evs []Event
	res, err := parseStream(strings.NewReader(in), func(e Event) { evs = append(evs, e) })
	if err != nil || res.Text != "done" || res.Usage.CacheWriteTokens != 6 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if len(evs) != 3 || evs[1].Tool != "mcp__artex__echo" || evs[2].Text != "echo:a" {
		t.Fatalf("events: %+v", evs)
	}
}

func TestParseStreamUsageLimit(t *testing.T) {
	in := `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","resetsAt":1800000000}}
{"type":"result","subtype":"success","is_error":true,"result":"You've hit your limit"}`
	res, err := parseStream(strings.NewReader(in), nil)
	if !errors.Is(err, ErrUsageLimit) || res.ResetsAt.Unix() != 1800000000 {
		t.Fatalf("want usage limit, got %v %+v", err, res)
	}
}

func TestArgs(t *testing.T) {
	a := strings.Join(Args(Job{Model: "sonnet", System: "sys"}, "/tmp/m.json"), " ")
	for _, want := range []string{"--model sonnet", "--tools  ", "--strict-mcp-config", "--mcp-config /tmp/m.json", "--allowedTools mcp__artex", "--system-prompt sys"} {
		if !strings.Contains(a, want) {
			t.Fatalf("args %q missing %q", a, want)
		}
	}
}

// A fake claude binary proves Run wiring: prompt on stdin, API key stripped, result parsed.
func TestRunWithFakeCLI(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "claude")
	script := `#!/bin/sh
p=$(cat)
if [ -n "$ANTHROPIC_API_KEY" ]; then echo '{"type":"result","is_error":true,"result":"api key leaked"}'; exit 0; fi
echo '{"type":"result","subtype":"success","is_error":false,"result":"got: '"$p"'"}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ANTHROPIC_API_KEY", "sk-should-not-pass")
	settingsOnce.Do(func() {}) // take over the global settings for this test
	settings = Settings{Binary: bin, MaxJobs: 1, Timeout: 10e9}
	jobSlots = make(chan struct{}, 1)

	p := &Provider{Model: "sonnet"}
	msg, _, _, err := p.Complete(context.Background(), llm.CompletionRequest{Messages: []llm.Message{llm.UserText("ping")}})
	if err != nil || msg.Text() != "got: ping" {
		t.Fatalf("msg=%q err=%v", msg.Text(), err)
	}
}

func TestFlattenMessages(t *testing.T) {
	out := FlattenMessages([]llm.Message{llm.UserText("a"), {Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("b")}}})
	if !bytes.Contains([]byte(out), []byte("User: a")) || !strings.Contains(out, "Assistant: b") {
		t.Fatal(out)
	}
}
