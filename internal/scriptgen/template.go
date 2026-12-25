package scriptgen

import (
	"context"
	"fmt"
	"strings"

	"ugc-agency/internal/core"
)

// Template writes simple scripts straight from the approved claims, with no
// model call and no cost. It stands in for Claude in local runs and tests,
// and every script it writes passes the rule checks.
type Template struct{}

var templateHooks = []string{
	"Here's a quick look at %s.",
	"Three seconds on what %s does.",
	"Thinking about %s? Watch this first.",
	"What %s actually does, in one clip.",
	"The short version of %s.",
}

var templateCTAs = []string{
	"See the link for details.",
	"Tap through to learn more.",
	"Check the link to see it in action.",
}

// Write returns b.Variants scripts. Each uses one or two approved claims,
// rotating through them, and states them as written.
func (Template) Write(_ context.Context, b core.Brief) ([]core.Script, error) {
	if len(b.ApprovedClaims) == 0 {
		return nil, fmt.Errorf("template writer: brief has no approved claims")
	}
	n := b.Variants
	if n < 1 {
		n = 1
	}
	out := make([]core.Script, 0, n)
	for i := 0; i < n; i++ {
		first := b.ApprovedClaims[i%len(b.ApprovedClaims)]
		claims := []core.Claim{first}
		if len(b.ApprovedClaims) > 1 {
			claims = append(claims, b.ApprovedClaims[(i+1)%len(b.ApprovedClaims)])
		}
		var body []string
		var ids []string
		for _, c := range claims {
			body = append(body, sentence(c.Text))
			ids = append(ids, c.ID)
		}
		out = append(out, core.Script{
			Hook:     fmt.Sprintf(templateHooks[i%len(templateHooks)], b.Product),
			Body:     strings.Join(body, " "),
			CTA:      templateCTAs[i%len(templateCTAs)],
			ClaimIDs: ids,
		})
	}
	return out, nil
}

// sentence makes a claim read as a sentence: capitalized, ending in a period.
func sentence(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	s = strings.ToUpper(s[:1]) + s[1:]
	if !strings.HasSuffix(s, ".") && !strings.HasSuffix(s, "!") && !strings.HasSuffix(s, "?") {
		s += "."
	}
	return s
}
