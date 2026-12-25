package store_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"ugc-agency/internal/core"
	"ugc-agency/internal/dbtest"
	"ugc-agency/internal/store"
	"ugc-agency/internal/vendor"
)

var seq atomic.Int64

// unique makes test data names distinct, since tests share one schema.
func unique(prefix string) string { return fmt.Sprintf("%s-%d", prefix, seq.Add(1)) }

func newStore(t *testing.T) *store.Store { return store.New(dbtest.Pool(t, "store")) }

func makeCreator(t *testing.T, s *store.Store) store.Creator {
	t.Helper()
	c, err := s.CreateCreator(context.Background(), store.CreatorInput{
		Name: unique("Nova"), Niche: "Smart home", Voice: "warm, clear", Look: "late 20s, casual",
		VendorSettings: vendor.Settings{InfiniteTalk: vendor.InfiniteTalkSettings{VoiceID: "v1", Size: "720p"}},
		Active:         true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func briefInput(creatorID int64) store.BriefInput {
	return store.BriefInput{
		ClientName: unique("Example Home"), CreatorID: creatorID, Product: "Smart Plug Mini",
		Facts:      []string{"Works with 2.4 GHz Wi-Fi"},
		Claims:     []core.Claim{{ID: "c1", Text: "Works with the app on iPhone and Android"}, {ID: "c2", Text: "Set schedules and timers"}},
		ApprovedBy: "Dana at Example Home",
		Variants:   3, Seconds: 30, AspectRatio: "9:16", MaxUSD: 2.5,
	}
}

func TestCreators(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	c := makeCreator(t, s)
	if c.ID == 0 || c.VendorSettings.InfiniteTalk.VoiceID != "v1" || !c.Active {
		t.Fatalf("created %+v", c)
	}

	got, err := s.GetCreator(ctx, c.ID)
	if err != nil || got.Name != c.Name || got.VendorSettings.InfiniteTalk.Size != "720p" {
		t.Fatalf("get: %+v, %v", got, err)
	}

	in := store.CreatorInput{Name: c.Name, Niche: "Tech", Look: "new look", Active: false}
	up, err := s.UpdateCreator(ctx, c.ID, in)
	if err != nil || up.Niche != "Tech" || up.Active || !up.UpdatedAt.After(c.UpdatedAt.Add(-1)) {
		t.Fatalf("update: %+v, %v", up, err)
	}

	list, err := s.ListCreators(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, x := range list {
		found = found || x.ID == c.ID
	}
	if !found {
		t.Error("created creator missing from list")
	}

	if _, err := s.GetCreator(ctx, -1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing creator: err = %v, want ErrNotFound", err)
	}
}

func TestCreatorValidation(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	var ve *store.ValidationError
	if _, err := s.CreateCreator(ctx, store.CreatorInput{}); !errors.As(err, &ve) || len(ve.Problems) != 2 {
		t.Fatalf("empty creator: err = %v", err)
	}
	c := makeCreator(t, s)
	_, err := s.CreateCreator(ctx, store.CreatorInput{Name: c.Name, Niche: "x"})
	if !errors.As(err, &ve) || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("duplicate name: err = %v", err)
	}
}

func TestBriefs(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	c := makeCreator(t, s)
	in := briefInput(c.ID)

	b, err := s.CreateBrief(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if b.ClientName != in.ClientName || b.Creator.ID != c.ID || len(b.Claims) != 2 || b.Claims[1].ID != "c2" ||
		b.MaxUSD != 2.5 || b.Status != "active" || len(b.Facts) != 1 {
		t.Fatalf("brief = %+v", b)
	}
	cb := b.Core()
	if err := cb.Validate(); err != nil || cb.Brand != in.ClientName || cb.Creator.Name != c.Name {
		t.Fatalf("core brief = %+v, %v", cb, err)
	}

	// A second brief for the same client reuses the client row.
	b2, err := s.CreateBrief(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if b2.ClientID != b.ClientID {
		t.Errorf("client not reused: %d vs %d", b2.ClientID, b.ClientID)
	}

	list, err := s.ListBriefs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) < 2 || list[0].ID != b2.ID {
		t.Errorf("list not newest first: %+v", list)
	}
}

func TestBriefValidation(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	c := makeCreator(t, s)
	in := briefInput(c.ID)
	in.ClientName, in.Claims, in.AspectRatio, in.MaxUSD = " ", nil, "4:5", -1
	_, err := s.CreateBrief(ctx, in)
	var ve *store.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("err = %v, want ValidationError", err)
	}
	for _, want := range []string{"client is required", "negative", "claim", "aspect"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
	in = briefInput(-1)
	if _, err := s.CreateBrief(ctx, in); !errors.As(err, &ve) || !strings.Contains(err.Error(), "creator") {
		t.Errorf("unknown creator: err = %v", err)
	}
}

func TestScriptsVideosAndSpend(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	b, err := s.CreateBrief(ctx, briefInput(makeCreator(t, s).ID))
	if err != nil {
		t.Fatal(err)
	}
	scripts := []core.Script{
		{Hook: "Lamp on a schedule?", Body: "Set it in the app.", CTA: "Link below.", ClaimIDs: []string{"c1", "c2"}},
		{Hook: "I tried it", Body: "Works for me.", ClaimIDs: []string{"c9"}},
	}
	saved, err := s.AddScripts(ctx, b.ID, "template", scripts, [][]string{nil, {"uses unapproved claim c9"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(saved) != 2 || !saved[0].Usable() || saved[1].Usable() {
		t.Fatalf("saved = %+v", saved)
	}
	list, err := s.ListScripts(ctx, b.ID)
	if err != nil || len(list) != 2 || list[0].Script.ClaimIDs[1] != "c2" || list[1].Problems[0] != "uses unapproved claim c9" {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if _, err := s.AddScripts(ctx, b.ID, "template", scripts, nil); err == nil {
		t.Error("expected an error for mismatched problem lists")
	}

	// Three videos: one done (cost below estimate), one failed, one skipped.
	var ids []int64
	for i, est := range []float64{0.5, 0.25, 0.75} {
		var v store.Video
		err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			var err error
			v, _, err = s.CreateVideo(ctx, tx, saved[0].ID, fmt.Sprintf("vendor%d", i), est)
			return err
		})
		if err != nil || v.Status != "queued" || v.EstimateUSD != est {
			t.Fatalf("create video: %+v, %v", v, err)
		}
		ids = append(ids, v.ID)
	}
	if spend, _ := s.BriefSpendUSD(ctx, b.ID); spend != 0 {
		t.Errorf("queued videos should count nothing, spend = %v", spend)
	}

	ok, reason, err := s.StartVideo(ctx, ids[0])
	if err != nil || !ok || reason != "" {
		t.Fatalf("start: %v %q %v", ok, reason, err)
	}
	if ok, reason, _ := s.StartVideo(ctx, ids[0]); ok || reason != "" {
		t.Error("a video must not start twice")
	}
	if err := s.FinishVideo(ctx, ids[0], "done", "infinitetalk-720p", 0.4, "runs/v.mp4", ""); err != nil {
		t.Fatal(err)
	}
	s.StartVideo(ctx, ids[1])
	if err := s.FinishVideo(ctx, ids[1], "failed", "", 0, "", "vendor down"); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishVideo(ctx, ids[2], "skipped", "", 0, "", "over the cap"); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishVideo(ctx, ids[2], "running", "", 0, "", ""); err == nil {
		t.Error("expected an error for a bad finish status")
	}

	v, err := s.GetVideo(ctx, ids[0])
	if err != nil || v.Status != "done" || v.CostUSD != 0.4 || v.FinishedAt == nil || v.Model != "infinitetalk-720p" {
		t.Fatalf("video = %+v, %v", v, err)
	}
	// done: max(0.40, 0.50) = 0.50; failed: max(0, 0.25) = 0.25; skipped: 0.
	spend, err := s.BriefSpendUSD(ctx, b.ID)
	if err != nil || spend != 0.75 {
		t.Errorf("spend = %v, %v; want 0.75", spend, err)
	}
	vids, err := s.ListVideos(ctx, b.ID)
	if err != nil || len(vids) != 3 {
		t.Errorf("videos = %+v, %v", vids, err)
	}
}

func TestApprovalsAreAppendOnly(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	claims := []core.Claim{{ID: "c1", Text: "Works with the app"}}
	a, err := s.RecordApproval(ctx, store.Approval{SubjectType: "script", SubjectID: 42, Decision: "approved", Reviewer: "russell", ClaimsSnapshot: claims})
	if err != nil {
		t.Fatal(err)
	}
	list, err := s.ListApprovals(ctx, "script", 42)
	if err != nil || len(list) == 0 || list[len(list)-1].ID != a.ID || list[len(list)-1].ClaimsSnapshot[0].Text != "Works with the app" {
		t.Fatalf("list = %+v, %v", list, err)
	}

	for _, stmt := range []string{
		"UPDATE approvals SET decision = 'rejected' WHERE id = $1",
		"DELETE FROM approvals WHERE id = $1",
	} {
		if _, err := s.Pool.Exec(ctx, stmt, a.ID); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("%q: err = %v, want append-only error", stmt, err)
		}
	}
	if _, err := s.Pool.Exec(ctx, "TRUNCATE approvals"); err == nil || !strings.Contains(err.Error(), "append-only") {
		t.Errorf("TRUNCATE: err = %v, want append-only error", err)
	}

	var ve *store.ValidationError
	if _, err := s.RecordApproval(ctx, store.Approval{SubjectType: "script", SubjectID: 1, Decision: "approved"}); !errors.As(err, &ve) {
		t.Errorf("no reviewer: err = %v", err)
	}
	if _, err := s.RecordApproval(ctx, store.Approval{SubjectType: "brief", SubjectID: 1, Decision: "approved", Reviewer: "x"}); err == nil {
		t.Error("expected the database to reject an unknown subject type")
	}
}

func TestStartVideoEnforcesCap(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	in := briefInput(makeCreator(t, s).ID)
	in.MaxUSD = 0.3
	b, err := s.CreateBrief(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := s.AddScripts(ctx, b.ID, "manual", []core.Script{{Hook: "h", Body: "b", ClaimIDs: []string{"c1"}}}, [][]string{nil})
	if err != nil {
		t.Fatal(err)
	}
	// $0.10 + $0.20 fits a $0.30 cap exactly (no float rounding skip);
	// the next $0.10 does not.
	var ids []int64
	for i, est := range []float64{0.1, 0.2, 0.1} {
		err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
			v, _, err := s.CreateVideo(ctx, tx, sc[0].ID, fmt.Sprintf("mock%d", i), est)
			ids = append(ids, v.ID)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for i, wantStart := range []bool{true, true, false} {
		ok, reason, err := s.StartVideo(ctx, ids[i])
		if err != nil || ok != wantStart {
			t.Fatalf("video %d: started=%v reason=%q err=%v, want started=%v", i, ok, reason, err, wantStart)
		}
		if !wantStart && !strings.Contains(reason, "$0.30 cap") {
			t.Errorf("skip reason = %q", reason)
		}
	}
	v, _ := s.GetVideo(ctx, ids[2])
	if v.Status != "skipped" || v.FinishedAt == nil {
		t.Errorf("third video = %+v, want skipped", v)
	}
	if _, _, err := s.StartVideo(ctx, -1); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing video: err = %v", err)
	}
}
