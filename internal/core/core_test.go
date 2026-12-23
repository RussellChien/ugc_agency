package core

import (
	"strings"
	"testing"
)

func validBrief() Brief {
	return Brief{
		Product:        "Plug",
		ApprovedClaims: []Claim{{ID: "c1", Text: "Works with the app"}},
		Creator:        Creator{Name: "Ava"},
		Variants:       2,
		Seconds:        30,
		AspectRatio:    "9:16",
	}
}

func TestValidateAcceptsValidBrief(t *testing.T) {
	if err := validBrief().Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
}

func TestValidateReportsEveryProblem(t *testing.T) {
	b := Brief{ApprovedClaims: []Claim{{ID: "c1", Text: "a"}, {ID: "c1", Text: "b"}}, AspectRatio: "4:3"}
	err := b.Validate()
	if err == nil {
		t.Fatal("Validate() = nil, want error")
	}
	for _, want := range []string{"product", "creator.name", "duplicate claim id", "variants", "seconds", "aspect_ratio"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

func TestCheckScript(t *testing.T) {
	b := validBrief()
	tests := []struct {
		name    string
		script  Script
		wantErr string // empty means the script should pass
	}{
		{"passes", Script{Hook: "Here's how it works.", Body: "Plug it in and open the app.", ClaimIDs: []string{"c1"}}, ""},
		{"unapproved claim", Script{Hook: "Hi.", Body: "Text.", ClaimIDs: []string{"c9"}}, `claim "c9"`},
		{"I tried", Script{Hook: "I tried this plug.", Body: "It is fine."}, "first-person"},
		{"curly apostrophe", Script{Hook: "I’ve been using it.", Body: "Fine."}, "first-person"},
		{"worked for me", Script{Hook: "Look.", Body: "It worked for me."}, "first-person"},
		{"my home", Script{Hook: "Look.", Body: "It runs my home now."}, "first-person"},
		{"empty body", Script{Hook: "Look."}, "body is empty"},
		{"too long", Script{Hook: "Look.", Body: strings.Repeat("word ", 100)}, "too long"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := strings.Join(CheckScript(b, tt.script), "; ")
			if tt.wantErr == "" && got != "" {
				t.Fatalf("CheckScript() = %q, want no problems", got)
			}
			if tt.wantErr != "" && !strings.Contains(got, tt.wantErr) {
				t.Fatalf("CheckScript() = %q, want it to contain %q", got, tt.wantErr)
			}
		})
	}
}

func TestExampleBriefLoadsAndItsScriptsPass(t *testing.T) {
	b, err := LoadBrief("../../briefs/example-smart-plug.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Scripts) == 0 {
		t.Fatal("example brief has no scripts")
	}
	for i, s := range b.Scripts {
		if p := CheckScript(b, s); len(p) > 0 {
			t.Errorf("script %d: %v", i+1, p)
		}
	}
}
