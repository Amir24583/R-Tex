package agent

import (
	"testing"

	claudeplan "github.com/Amir24583/artex-claude-plan"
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
