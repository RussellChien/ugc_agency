// Package core holds the domain types shared across the pipeline: briefs,
// approved claims, creators and scripts, plus the rules a script must pass.
package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// Claim is a product claim the client has approved for use in scripts.
type Claim struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// Creator describes the AI creator who presents the content.
type Creator struct {
	Name  string `json:"name"`
	Niche string `json:"niche"`
	Voice string `json:"voice"`
	Look  string `json:"look"`
}

// Script is one spoken video script. ClaimIDs lists the approved claims it uses.
type Script struct {
	Hook     string   `json:"hook"`
	Body     string   `json:"body"`
	CTA      string   `json:"cta"`
	ClaimIDs []string `json:"claim_ids"`
}

// Text returns the full spoken text of the script.
func (s Script) Text() string {
	var parts []string
	for _, p := range []string{s.Hook, s.Body, s.CTA} {
		if t := strings.TrimSpace(p); t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, " ")
}

// Brief is everything a client gives us for one piece of work.
type Brief struct {
	Brand          string   `json:"brand"`
	Product        string   `json:"product"`
	Facts          []string `json:"facts"`
	ApprovedClaims []Claim  `json:"approved_claims"`
	Creator        Creator  `json:"creator"`
	Variants       int      `json:"variants"`
	Seconds        int      `json:"seconds"`
	AspectRatio    string   `json:"aspect_ratio"`
	// Scripts are optional ready-made scripts, used instead of generating them.
	Scripts []Script `json:"scripts,omitempty"`
}

var aspectRatios = map[string]bool{"9:16": true, "1:1": true, "16:9": true}

// LoadBrief reads and validates a brief from a JSON file.
func LoadBrief(path string) (Brief, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Brief{}, err
	}
	var b Brief
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil {
		return Brief{}, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := b.Validate(); err != nil {
		return Brief{}, fmt.Errorf("invalid brief %s: %w", path, err)
	}
	return b, nil
}

// Validate reports every problem with the brief at once.
func (b Brief) Validate() error {
	var problems []string
	if strings.TrimSpace(b.Product) == "" {
		problems = append(problems, "product is required")
	}
	if strings.TrimSpace(b.Creator.Name) == "" {
		problems = append(problems, "creator.name is required")
	}
	if len(b.ApprovedClaims) == 0 {
		problems = append(problems, "at least one approved claim is required")
	}
	seen := map[string]bool{}
	for i, c := range b.ApprovedClaims {
		if strings.TrimSpace(c.ID) == "" || strings.TrimSpace(c.Text) == "" {
			problems = append(problems, fmt.Sprintf("approved_claims[%d] needs an id and text", i))
			continue
		}
		if seen[c.ID] {
			problems = append(problems, fmt.Sprintf("duplicate claim id %q", c.ID))
		}
		seen[c.ID] = true
	}
	if b.Variants < 1 || b.Variants > 20 {
		problems = append(problems, "variants must be between 1 and 20")
	}
	if b.Seconds < 5 || b.Seconds > 90 {
		problems = append(problems, "seconds must be between 5 and 90")
	}
	if !aspectRatios[b.AspectRatio] {
		problems = append(problems, "aspect_ratio must be 9:16, 1:1 or 16:9")
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

// Claim looks up an approved claim by id.
func (b Brief) Claim(id string) (Claim, bool) {
	for _, c := range b.ApprovedClaims {
		if c.ID == id {
			return c, true
		}
	}
	return Claim{}, false
}

// wordsPerSecond is a typical speaking pace (about 160 words a minute).
const wordsPerSecond = 2.7

// firstPerson catches lines where an AI creator claims a personal experience
// it cannot have. It is a first line of defense; human review still applies.
var firstPerson = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bI(?:['’]ve| have)? (?:tried|used|tested|bought|been using)\b`),
	regexp.MustCompile(`(?i)\b(?:worked|works) for me\b`),
	regexp.MustCompile(`(?i)\bchanged my life\b`),
	regexp.MustCompile(`(?i)\bmy (?:results|experience|skin|home|house|apartment|kitchen|family)\b`),
}

// CheckScript returns the reasons a script cannot be used, or nil if it passes.
// It cannot spot unapproved claims written as free text; human review covers that.
func CheckScript(b Brief, s Script) []string {
	var problems []string
	if strings.TrimSpace(s.Hook) == "" {
		problems = append(problems, "hook is empty")
	}
	if strings.TrimSpace(s.Body) == "" {
		problems = append(problems, "body is empty")
	}
	for _, id := range s.ClaimIDs {
		if _, ok := b.Claim(id); !ok {
			problems = append(problems, fmt.Sprintf("claim %q is not on the approved list", id))
		}
	}
	text := s.Text()
	for _, re := range firstPerson {
		if m := re.FindString(text); m != "" {
			problems = append(problems, fmt.Sprintf("first-person experience claim: %q", m))
		}
	}
	maxWords := int(float64(b.Seconds) * wordsPerSecond)
	if n := len(strings.Fields(text)); n > maxWords {
		problems = append(problems, fmt.Sprintf("too long: %d words for %ds (max %d)", n, b.Seconds, maxWords))
	}
	return problems
}
