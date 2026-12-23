package scriptgen

import (
	"context"
	"testing"

	"ugc-agency/internal/core"
)

func TestParseScriptsHandlesFencesAndTrims(t *testing.T) {
	raw := "Here you go:\n```json\n{\"scripts\":[" +
		`{"hook":"a","body":"b","cta":"c","claim_ids":["c1"]},` +
		`{"hook":"d","body":"e","cta":"f","claim_ids":[]},` +
		`{"hook":"g","body":"h","cta":"i","claim_ids":[]}` +
		"]}\n```"
	got, err := ParseScripts(raw, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d scripts, want 2", len(got))
	}
	if got[0].Hook != "a" || got[0].ClaimIDs[0] != "c1" {
		t.Fatalf("first script parsed wrong: %+v", got[0])
	}
}

func TestParseScriptsRejectsBadReplies(t *testing.T) {
	for _, raw := range []string{"no json here", `{"scripts": []}`, `{"scripts": [}`} {
		if _, err := ParseScripts(raw, 3); err == nil {
			t.Errorf("ParseScripts(%q) = nil error, want error", raw)
		}
	}
}

func TestFromBrief(t *testing.T) {
	if _, err := (FromBrief{}).Write(context.Background(), core.Brief{}); err == nil {
		t.Error("want error for a brief with no scripts")
	}
	b := core.Brief{Scripts: []core.Script{{Hook: "x"}}}
	got, err := (FromBrief{}).Write(context.Background(), b)
	if err != nil || len(got) != 1 {
		t.Errorf("Write() = %v, %v; want 1 script", got, err)
	}
}
