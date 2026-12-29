// Package claudeplan runs ARTEX's model calls as `claude -p` jobs on the
// operator's own Claude plan, through the real Claude Code CLI (the same way
// moneybot's desk does). Tools stay in ARTEX: a job reaches them through a
// localhost MCP endpoint (see Serve), so ARTEX's scope gates and hooks still
// decide every call.
package claudeplan

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// ErrUsageLimit means the plan's usage limit was hit; the caller should pause
// and retry later instead of failing the task.
var ErrUsageLimit = errors.New("claude plan usage limit reached")

// Settings come from the environment so the model can be switched without a rebuild:
//
//	ARTEX_CLAUDE_BIN      claude binary (default "claude")
//	ARTEX_CLAUDE_MAX_JOBS concurrent jobs across ARTEX (default 2)
//	ARTEX_CLAUDE_TIMEOUT  per-job wall clock, Go duration (default 30m)
type Settings struct {
	Binary  string
	MaxJobs int
	Timeout time.Duration
}

func settingsFromEnv() Settings {
	s := Settings{Binary: "claude", MaxJobs: 2, Timeout: 30 * time.Minute}
	if v := strings.TrimSpace(os.Getenv("ARTEX_CLAUDE_BIN")); v != "" {
		s.Binary = v
	}
	if v := strings.TrimSpace(os.Getenv("ARTEX_CLAUDE_MAX_JOBS")); v != "" {
		var n int
		if _, err := fmt.Sscan(v, &n); err == nil && n > 0 {
			s.MaxJobs = n
		}
	}
	if v := strings.TrimSpace(os.Getenv("ARTEX_CLAUDE_TIMEOUT")); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			s.Timeout = d
		}
	}
	return s
}

var (
	settingsOnce sync.Once
	settings     Settings
	jobSlots     chan struct{}
)

func global() (Settings, chan struct{}) {
	settingsOnce.Do(func() {
		settings = settingsFromEnv()
		jobSlots = make(chan struct{}, settings.MaxJobs)
	})
	return settings, jobSlots
}

// Job is one `claude -p` run.
type Job struct {
	Model   string // "sonnet", "opus", or a full id; "" = CLI default
	Effort  string // low|medium|high|xhigh|max; "" = CLI default
	System  string
	Prompt  string
	WorkDir string // empty = a fresh temp dir
	// MCP, when set, is the only MCP server the job sees, and its tools are the
	// only tools it can use (Claude Code's built-ins are all disabled).
	MCP *Server
	// OnEvent gets each assistant text / tool call / tool result as it streams.
	OnEvent func(Event)
}

// Event is a simplified stream-json event.
type Event struct {
	Kind      string // "text" | "tool_use" | "tool_result"
	Text      string
	Tool      string
	ToolUseID string
	Input     json.RawMessage
	IsError   bool
}

// Usage mirrors the token counts on the final result line.
type Usage struct {
	InputTokens, OutputTokens, CacheReadTokens, CacheWriteTokens int
}

// Result is the outcome of a finished job.
type Result struct {
	Text       string
	StopReason string
	Usage      Usage
	ResetsAt   time.Time // set with ErrUsageLimit when the CLI reported it
}

// Args builds the CLI argument list for a job (exported for tests).
func Args(j Job, mcpConfigPath string) []string {
	args := []string{"-p", "--output-format", "stream-json", "--verbose",
		"--no-session-persistence", "--disable-slash-commands",
		"--setting-sources", "", "--strict-mcp-config", "--tools", ""}
	if j.System != "" {
		args = append(args, "--system-prompt", j.System)
	}
	if j.Model != "" {
		args = append(args, "--model", j.Model)
	}
	if j.Effort != "" {
		args = append(args, "--effort", j.Effort)
	}
	if mcpConfigPath != "" {
		args = append(args, "--mcp-config", mcpConfigPath, "--allowedTools", "mcp__"+ServerName)
	}
	return args
}

// Run executes a job, holding one of the global job slots for its duration.
func Run(ctx context.Context, j Job) (Result, error) {
	st, slots := global()
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	case <-ctx.Done():
		return Result{}, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(ctx, st.Timeout)
	defer cancel()

	dir := j.WorkDir
	if dir == "" {
		d, err := os.MkdirTemp("", "claudeplan-")
		if err != nil {
			return Result{}, err
		}
		defer os.RemoveAll(d)
		dir = d
	}
	cfgPath := ""
	if j.MCP != nil {
		f, err := os.CreateTemp("", "claudeplan-mcp-*.json")
		if err != nil {
			return Result{}, err
		}
		defer os.Remove(f.Name())
		_ = f.Chmod(0o600) // holds the per-job bearer token
		if _, err := f.Write(j.MCP.ConfigJSON()); err != nil {
			f.Close()
			return Result{}, err
		}
		f.Close()
		cfgPath = f.Name()
	}

	cmd := exec.CommandContext(ctx, st.Binary, Args(j, cfgPath)...)
	cmd.Dir = dir
	// The CLI drops an HTTP tool call after 60s by default; scans and approvals take longer.
	cmd.Env = append(jobEnv(), fmt.Sprintf("MCP_TOOL_TIMEOUT=%d", st.Timeout.Milliseconds()))
	cmd.Stdin = strings.NewReader(j.Prompt)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Result{}, err
	}
	if err := cmd.Start(); err != nil {
		return Result{}, fmt.Errorf("start %s: %w", st.Binary, err)
	}
	res, perr := parseStream(stdout, j.OnEvent)
	werr := cmd.Wait()
	if perr != nil {
		return res, perr
	}
	if ctx.Err() != nil {
		return res, fmt.Errorf("claude -p: %w", ctx.Err())
	}
	if werr != nil {
		msg := strings.TrimSpace(stderr.String())
		if IsUsageLimitText(msg) {
			return res, ErrUsageLimit
		}
		return res, fmt.Errorf("claude -p failed: %v: %s", werr, clip(msg, 400))
	}
	return res, nil
}

// jobEnv drops ANTHROPIC_API_KEY so the CLI bills the plan
// (CLAUDE_CODE_OAUTH_TOKEN from `claude setup-token`), never an API key.
func jobEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "ANTHROPIC_API_KEY=") || strings.HasPrefix(kv, "ANTHROPIC_AUTH_TOKEN=") {
			continue
		}
		env = append(env, kv)
	}
	return env
}

type streamLine struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`
	Message *struct {
		Content []struct {
			Type      string          `json:"type"`
			Text      string          `json:"text"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Input     json.RawMessage `json:"input"`
			ToolUseID string          `json:"tool_use_id"`
			Content   json.RawMessage `json:"content"`
			IsError   bool            `json:"is_error"`
		} `json:"content"`
	} `json:"message"`
	RateLimit *struct {
		Status   string `json:"status"`
		ResetsAt int64  `json:"resetsAt"`
	} `json:"rate_limit_info"`
	// result line
	IsError    bool     `json:"is_error"`
	Result     string   `json:"result"`
	StopReason string   `json:"stop_reason"`
	Errors     []string `json:"errors"`
	Usage      *struct {
		InputTokens      int `json:"input_tokens"`
		OutputTokens     int `json:"output_tokens"`
		CacheReadTokens  int `json:"cache_read_input_tokens"`
		CacheWriteTokens int `json:"cache_creation_input_tokens"`
	} `json:"usage"`
}

// parseStream reads stream-json lines until the result line.
func parseStream(r interface{ Read([]byte) (int, error) }, on func(Event)) (Result, error) {
	if on == nil {
		on = func(Event) {}
	}
	var res Result
	var limited bool
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	sawResult := false
	for sc.Scan() {
		var ln streamLine
		if json.Unmarshal(sc.Bytes(), &ln) != nil {
			continue
		}
		switch ln.Type {
		case "rate_limit_event":
			if ln.RateLimit != nil && ln.RateLimit.Status == "rejected" {
				limited = true
				if ln.RateLimit.ResetsAt > 0 {
					res.ResetsAt = time.Unix(ln.RateLimit.ResetsAt, 0)
				}
			}
		case "assistant", "user":
			if ln.Message == nil {
				continue
			}
			for _, b := range ln.Message.Content {
				switch b.Type {
				case "text":
					if ln.Type == "assistant" && strings.TrimSpace(b.Text) != "" {
						on(Event{Kind: "text", Text: b.Text})
					}
				case "tool_use":
					on(Event{Kind: "tool_use", Tool: b.Name, ToolUseID: b.ID, Input: b.Input})
				case "tool_result":
					on(Event{Kind: "tool_result", ToolUseID: b.ToolUseID, Text: resultText(b.Content), IsError: b.IsError})
				}
			}
		case "result":
			sawResult = true
			res.Text = ln.Result
			res.StopReason = ln.StopReason
			if ln.Usage != nil {
				// norma convention: InputTokens includes the cache buckets
				res.Usage = Usage{ln.Usage.InputTokens + ln.Usage.CacheReadTokens + ln.Usage.CacheWriteTokens, ln.Usage.OutputTokens, ln.Usage.CacheReadTokens, ln.Usage.CacheWriteTokens}
			}
			if ln.IsError {
				msg := ln.Result
				if msg == "" {
					msg = strings.Join(ln.Errors, "; ")
				}
				if limited || IsUsageLimitText(msg) {
					return res, ErrUsageLimit
				}
				return res, fmt.Errorf("claude -p error (%s): %s", ln.Subtype, clip(msg, 400))
			}
		}
	}
	if err := sc.Err(); err != nil {
		return res, err
	}
	if limited {
		return res, ErrUsageLimit
	}
	if !sawResult {
		return res, errors.New("claude -p ended without a result line")
	}
	return res, nil
}

// resultText flattens a tool_result content (string or block list).
func resultText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) == nil {
		var b strings.Builder
		for _, x := range blocks {
			b.WriteString(x.Text)
		}
		return b.String()
	}
	return string(raw)
}

// IsUsageLimitText recognises the CLI's plan-limit messages.
func IsUsageLimitText(s string) bool {
	l := strings.ToLower(s)
	return strings.Contains(l, "usage limit") || strings.Contains(l, "limit reached") ||
		strings.Contains(l, "hit your limit") || strings.Contains(l, "rate_limit")
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
