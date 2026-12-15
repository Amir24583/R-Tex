package claudeplan

import (
	"context"
	"iter"
	"strings"

	"github.com/Autumn-27/norma/llm"
)

// Provider is an llm.Provider for ARTEX's tool-less one-shot calls
// (compaction summaries, side questions, the profile "test" button): it
// flattens the request into one `claude -p` prompt. Agent runs with tools do
// NOT go through here; ARTEX hands those to Run with an MCP Server instead.
type Provider struct {
	Model  string
	Effort string
}

var _ llm.Provider = (*Provider)(nil)

// Complete runs the request as a single job.
func (p *Provider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	res, err := Run(ctx, Job{Model: p.Model, Effort: p.Effort,
		System: strings.Join(req.System, "\n\n"), Prompt: FlattenMessages(req.Messages)})
	u := llm.Usage{InputTokens: res.Usage.InputTokens, OutputTokens: res.Usage.OutputTokens,
		CacheReadTokens: res.Usage.CacheReadTokens, CacheWriteTokens: res.Usage.CacheWriteTokens}
	if err != nil {
		return llm.Message{}, "", u, err
	}
	stop := res.StopReason
	if stop == "" {
		stop = "end_turn"
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(res.Text)}}, stop, u, nil
}

// Stream is Complete delivered as one text delta.
func (p *Provider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		msg, stop, u, err := p.Complete(ctx, req)
		if err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		_ = yield(llm.StreamEvent{Type: llm.SEMessageStart}, nil) &&
			yield(llm.StreamEvent{Type: llm.SETextDelta, Text: msg.Text()}, nil) &&
			yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: stop, Usage: u}, nil) &&
			yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}

// FlattenMessages renders a conversation as one prompt. A single user turn is
// passed through as-is.
func FlattenMessages(msgs []llm.Message) string {
	if len(msgs) == 1 && msgs[0].Role == llm.RoleUser {
		return msgs[0].Text()
	}
	var b strings.Builder
	for _, m := range msgs {
		role := "User"
		if m.Role == llm.RoleAssistant {
			role = "Assistant"
		}
		for _, c := range m.Content {
			var t string
			switch c.Type {
			case llm.BlockText:
				t = c.Text
			case llm.BlockToolUse:
				t = "[called tool " + c.Name + " with " + string(c.Input) + "]"
			case llm.BlockToolResult:
				var parts []string
				for _, x := range c.Content {
					parts = append(parts, x.Text)
				}
				t = "[tool result] " + strings.Join(parts, "\n")
			}
			if strings.TrimSpace(t) != "" {
				b.WriteString(role + ": " + t + "\n\n")
			}
		}
	}
	return strings.TrimSpace(b.String())
}
