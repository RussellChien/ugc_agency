// Package scriptgen produces video scripts for a brief, either from the brief
// itself or by asking Claude to write them.
package scriptgen

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"

	"ugc-agency/internal/core"
)

// Writer produces scripts for a brief.
type Writer interface {
	Write(ctx context.Context, b core.Brief) ([]core.Script, error)
}

// FromBrief returns the ready-made scripts stored in the brief.
type FromBrief struct{}

func (FromBrief) Write(_ context.Context, b core.Brief) ([]core.Script, error) {
	if len(b.Scripts) == 0 {
		return nil, errors.New("the brief has no scripts: add some, or use -scripts claude")
	}
	return b.Scripts, nil
}

// DefaultModel is the Claude model used to write scripts.
const DefaultModel = "claude-opus-5-6"

// Claude writes scripts with the Claude API.
type Claude struct {
	Client anthropic.Client
	Model  string
}

// NewClaude returns a writer that reads credentials from the environment
// (ANTHROPIC_API_KEY, or an `ant auth login` profile).
func NewClaude(model string) *Claude {
	return &Claude{Client: anthropic.NewClient(), Model: model}
}

const systemPrompt = `You write short UGC-style video ad scripts spoken by an AI creator.

The creator is openly AI-generated, and every video is labeled as AI. So the creator:
- never claims a personal experience: no "I tried", "I've been using", "it worked for me", "in my home";
- never pretends to be human;
- shows and explains instead: demos ("here's how it works"), how-tos, comparisons, plain explanations.

Product claims: use only the approved claims in the brief, reworded naturally if needed, and list the ids of the ones each script uses in claim_ids. You may describe the product with the listed facts. Make no other claims about results, savings, health or comparisons with named competitors.

Write in the creator's voice as spoken language: short sentences, no hashtags, no emojis, no stage directions. Give each variant a different kind of hook (a question, a problem, a surprising fact, a demo-first opening).

Respond with only a JSON object, no other text:
{"scripts":[{"hook":"...","body":"...","cta":"...","claim_ids":["..."]}]}`

func (c *Claude) Write(ctx context.Context, b core.Brief) ([]core.Script, error) {
	forPrompt := b
	forPrompt.Scripts = nil
	briefJSON, err := json.MarshalIndent(forPrompt, "", "  ")
	if err != nil {
		return nil, err
	}
	prompt := fmt.Sprintf(
		"Write %d different script variants for this brief. Each must fit in %d seconds when spoken (at most about %d words in total).\n\nBrief:\n%s",
		b.Variants, b.Seconds, int(float64(b.Seconds)*2.5), briefJSON)

	resp, err := c.Client.Beta.Messages.New(ctx, anthropic.BetaMessageNewParams{
		Model:     c.Model,
		MaxTokens: 16000,
		Betas:     []anthropic.AnthropicBeta{anthropic.AnthropicBetaServerSideFallback2026_07_01},
		Fallbacks: anthropic.BetaFallbacksParamOfDefault(),
		System:    []anthropic.BetaTextBlockParam{{Text: systemPrompt}},
		Messages: []anthropic.BetaMessageParam{
			anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock(prompt)),
		},
	})
	if err != nil {
		return nil, fmt.Errorf("claude: %w", err)
	}
	switch resp.StopReason {
	case anthropic.BetaStopReasonRefusal:
		return nil, fmt.Errorf("claude declined the request: %s", resp.StopDetails.Explanation)
	case anthropic.BetaStopReasonMaxTokens:
		return nil, errors.New("claude's reply was cut off at the token limit")
	}
	var text strings.Builder
	for _, block := range resp.Content {
		if t, ok := block.AsAny().(anthropic.BetaTextBlock); ok {
			text.WriteString(t.Text)
		}
	}
	return ParseScripts(text.String(), b.Variants)
}

// ParseScripts extracts scripts from a model reply that should hold one JSON
// object, tolerating code fences or stray text around it. It keeps at most want scripts.
func ParseScripts(raw string, want int) ([]core.Script, error) {
	start, end := strings.Index(raw, "{"), strings.LastIndex(raw, "}")
	if start < 0 || end <= start {
		return nil, fmt.Errorf("no JSON object in reply: %q", truncate(raw, 200))
	}
	var out struct {
		Scripts []core.Script `json:"scripts"`
	}
	if err := json.Unmarshal([]byte(raw[start:end+1]), &out); err != nil {
		return nil, fmt.Errorf("reply is not valid JSON: %w", err)
	}
	if len(out.Scripts) == 0 {
		return nil, errors.New("reply contained no scripts")
	}
	if want > 0 && len(out.Scripts) > want {
		out.Scripts = out.Scripts[:want]
	}
	return out.Scripts, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
