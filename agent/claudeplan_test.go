package agent

import (
	"context"
	"testing"

	claudeplan "github.com/Amir24583/artex-claude-plan"
	"github.com/Autumn-27/norma/llm"

	"github.com/Autumn-27/artex/llmrec"
	"github.com/Autumn-27/artex/sidequestion"
)

func TestClaudePlanProfile(t *testing.T) {
	c := ConfigFrom("claude-plan", "", "https://ignored", "sk-ignored", "")
	if c.NeedsAPIKey() || c.APIKey != "" || c.BaseURL != "" || c.Model != "sonnet" || c.Provider() != FormatClaudePlan {
		t.Fatalf("config: %+v", c)
	}
	c.Model, c.ReasoningEffort = "opus", "high"
	p, err := c.NewProvider()
	if err != nil {
		t.Fatal(err)
	}
	cp, ok := p.(*claudeplan.Provider)
	if !ok || cp.Model != "opus" || cp.Effort != "high" {
		t.Fatalf("provider: %#v", p)
	}
}

// Real tasks reach captureRun with the provider wrapped; missing the wrapper
// sent agent runs to the tool-less one-shot path.
func TestClaudePlanForLooksThroughWrappers(t *testing.T) {
	cp := &claudeplan.Provider{Model: "sonnet"}
	rec := llmrec.Wrap(cp, nil, "sonnet", "", "", "", nil)
	wrapped := &noaBudgetProvider{Provider: sidequestion.Bind(rec, sidequestion.Model{}), window: 1}
	if _, got, r := claudePlanFor(context.Background(), wrapped); got != cp || r != rec {
		t.Fatalf("got provider %v recorder %v", got, r)
	}
	var other llm.Provider = &noaBudgetProvider{}
	if _, got, _ := claudePlanFor(context.Background(), other); got != nil {
		t.Fatal("non Claude-plan provider matched")
	}
}
