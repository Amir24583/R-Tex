package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	claudeplan "github.com/Amir24583/artex-claude-plan"
	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/intercept"
	"github.com/Autumn-27/artex/llmrec"
)

// FormatClaudePlan marks a profile that runs on the operator's own Claude plan
// through the Claude Code CLI (`claude -p`), signed in with
// CLAUDE_CODE_OAUTH_TOKEN. Keyless: no API key is used or sent.
const FormatClaudePlan = "claude-plan"

// maxLimitWait caps how long one run sleeps on a plan usage limit before giving up.
const maxLimitWait = 6 * time.Hour

// claudePlanFor looks through ARTEX's provider wrappers (task routing, pool,
// side-question capture, usage recorder) for a Claude-plan provider. nil = the
// profile is not on the Claude plan. ctx comes back tagged for metering on rec.
func claudePlanFor(ctx context.Context, p llm.Provider) (context.Context, *claudeplan.Provider, *llmrec.Recorder) {
	var rec *llmrec.Recorder
	for p != nil {
		if cp, ok := p.(*claudeplan.Provider); ok {
			return ctx, cp, rec
		}
		if r, ok := p.(*llmrec.Recorder); ok {
			rec = r
		}
		w, ok := p.(interface {
			UnwrapProvider(context.Context) (context.Context, llm.Provider)
		})
		if !ok {
			break
		}
		ctx, p = w.UnwrapProvider(ctx)
	}
	return ctx, nil, nil
}

// runClaudePlan is captureRun for a Claude-plan profile: the whole agent run
// is one `claude -p` job, and the session's tools are served to it over a
// localhost MCP endpoint, so every call still passes ARTEX's permission rules,
// hooks (scope/approval gates), output caps and untrusted framing.
func runClaudePlan(ctx context.Context, p *claudeplan.Provider, meter *llmrec.Recorder, opts agentcore.Options, input string, emit func(db.Activity)) (string, harness.TerminalReason, error) {
	ctx, auditTrace := intercept.WithTrace(ctx, input, nil)
	defer auditTrace.Finish()
	rec := func(r db.Activity) {
		if r.Kind == "text" || r.Kind == "tool_result" {
			auditTrace.Append(db.InterceptContextEntry{Kind: r.Kind, Tool: r.Tool, ToolUseID: r.ToolUseID, Text: r.Detail, IsError: r.IsError})
		}
		if emit != nil {
			emit(r)
		}
	}
	if opts.MaxDuration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, opts.MaxDuration)
		defer cancel()
	}
	tools := opts.Tools
	if opts.Todos != nil { // agentcore.NewSession adds it on the normal path
		tools = append(tools[:len(tools):len(tools)], opts.Todos.Tool())
	}
	srv, err := claudeplan.Serve(ctx, tools, claudeplan.ExecOptions{
		PermissionMode:     opts.PermissionMode,
		WorkingDir:         opts.WorkingDir,
		OutputDir:          opts.ToolOutputDir,
		MaxToolOutputChars: opts.MaxToolOutputChars,
		BashEnv:            opts.BashEnv,
		Hooks:              opts.Hooks,
		Untrusted:          opts.UntrustedOutputBoundary,
	})
	if err != nil {
		return "", harness.ReasonModelError, err
	}
	defer srv.Close()

	system := strings.Join(opts.SystemPrompt, "\n\n")
	if opts.UntrustedOutputBoundary {
		system += "\n\n" + claudeplan.UntrustedSystemNote
	}
	const prefix = "mcp__" + claudeplan.ServerName + "__"
	toolNames := map[string]string{}
	job := claudeplan.Job{Model: p.Model, Effort: p.Effort, System: system, Prompt: input,
		WorkDir: opts.WorkingDir, MCP: srv,
		OnEvent: func(e claudeplan.Event) {
			if e.Kind == "tool_use" || e.Kind == "tool_result" {
				intercept.TouchStatefulHeartbeat(ctx) // as captureRunSession does
			}
			switch e.Kind {
			case "text":
				s := strings.TrimSpace(e.Text)
				rec(db.Activity{Kind: "text", Summary: firstLine(s, 200), Detail: s})
			case "tool_use":
				name := strings.TrimPrefix(e.Tool, prefix)
				toolNames[e.ToolUseID] = name
				in := string(e.Input)
				auditTrace.Start(e.ToolUseID, name, e.Input)
				rec(db.Activity{Kind: "tool_use", Tool: name, ToolUseID: e.ToolUseID, Summary: name + " " + firstLine(in, 200), Detail: in})
			case "tool_result":
				auditTrace.Complete(e.ToolUseID, e.Text, e.IsError)
				rec(db.Activity{Kind: "tool_result", Tool: toolNames[e.ToolUseID], ToolUseID: e.ToolUseID, IsError: e.IsError, Summary: firstLine(e.Text, 200), Detail: e.Text})
			}
		}}

	deadline := time.Now().Add(maxLimitWait)
	for {
		start := time.Now()
		res, err := claudeplan.Run(ctx, job)
		u := res.Usage
		if meter != nil {
			meter.Meter(ctx, llm.Usage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
				CacheReadTokens: u.CacheReadTokens, CacheWriteTokens: u.CacheWriteTokens}, time.Since(start), err)
		}
		usage := func(a db.Activity) db.Activity {
			a.InputTokens, a.OutputTokens, a.CacheReadTokens, a.CacheWriteTokens = &u.InputTokens, &u.OutputTokens, &u.CacheReadTokens, &u.CacheWriteTokens
			return a
		}
		if errors.Is(err, claudeplan.ErrUsageLimit) {
			// Pause, not fail: wait for the plan window to reset, then rerun the round.
			wait := time.Until(res.ResetsAt)
			if res.ResetsAt.IsZero() || wait <= 0 {
				wait = 15 * time.Minute
			}
			if time.Now().Add(wait).After(deadline) {
				rec(db.Activity{Kind: "result", IsError: true, Summary: "Claude plan usage limit: gave up waiting", Detail: err.Error()})
				return "", harness.ReasonModelError, err
			}
			rec(db.Activity{Kind: "text", Summary: fmt.Sprintf("Claude plan usage limit hit; paused until %s", time.Now().Add(wait).Format(time.RFC3339))})
			select {
			case <-ctx.Done():
				return "", harness.ReasonAbortedTools, ctx.Err()
			case <-time.After(wait + time.Minute):
				continue
			}
		}
		if err != nil {
			if ctx.Err() != nil {
				reason := harness.ReasonAbortedTools
				if errors.Is(ctx.Err(), context.DeadlineExceeded) {
					reason = harness.ReasonTimeout
				}
				rec(usage(db.Activity{Kind: "result", Summary: "run stopped: " + ctx.Err().Error()}))
				return res.Text, reason, ctx.Err()
			}
			rec(usage(db.Activity{Kind: "result", IsError: true, Summary: "execution error: " + firstLine(err.Error(), 300), Detail: err.Error()}))
			return res.Text, harness.ReasonModelError, err
		}
		rec(usage(db.Activity{Kind: "result", Summary: firstLine(res.Text, 400), Detail: res.Text}))
		return res.Text, harness.ReasonCompleted, nil
	}
}
