package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"ugc-agency/internal/core"
	"ugc-agency/internal/store"
	"ugc-agency/internal/vendor"
)

func createVideo(t *testing.T, s *store.Store, scriptID int64, vendorName string, est float64) (store.Video, bool) {
	t.Helper()
	var v store.Video
	var created bool
	err := pgx.BeginFunc(context.Background(), s.Pool, func(tx pgx.Tx) error {
		var err error
		v, created, err = s.CreateVideo(context.Background(), tx, scriptID, vendorName, est)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return v, created
}

func oneScript(t *testing.T, s *store.Store, maxUSD float64) (store.Brief, store.Script) {
	t.Helper()
	in := briefInput(makeCreator(t, s).ID)
	in.MaxUSD = maxUSD
	b, err := s.CreateBrief(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := s.AddScripts(context.Background(), b.ID, "manual", []core.Script{{Hook: "h", Body: "b", ClaimIDs: []string{"c1"}}}, [][]string{nil})
	if err != nil {
		t.Fatal(err)
	}
	return b, sc[0]
}

func TestOneActiveVideoPerScriptAndVendor(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	_, sc := oneScript(t, s, 0)

	v1, created := createVideo(t, s, sc.ID, "mock", 0.5)
	if !created {
		t.Fatal("first video not created")
	}
	if _, created := createVideo(t, s, sc.ID, "mock", 0.5); created {
		t.Error("a second queued video for the same script and vendor was created")
	}
	if _, created := createVideo(t, s, sc.ID, "other", 0.5); !created {
		t.Error("a different vendor should be allowed")
	}
	// Once the first fails, the script can be tried again with that vendor.
	s.StartVideo(ctx, v1.ID)
	if err := s.FinishVideo(ctx, v1.ID, "failed", "", 0, "", "vendor down"); err != nil {
		t.Fatal(err)
	}
	if _, created := createVideo(t, s, sc.ID, "mock", 0.5); !created {
		t.Error("retry after a failure should be allowed")
	}
}

func TestFinishVideoGuardsState(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	_, sc := oneScript(t, s, 0)
	v, _ := createVideo(t, s, sc.ID, "mock", 0.5)
	if err := s.FinishVideo(ctx, v.ID, "done", "m", 0.4, "f.mp4", ""); !errors.Is(err, store.ErrWrongState) {
		t.Errorf("done on a queued video: err = %v, want ErrWrongState", err)
	}
	s.StartVideo(ctx, v.ID)
	if err := s.FinishVideo(ctx, v.ID, "skipped", "", 0, "", "x"); !errors.Is(err, store.ErrWrongState) {
		t.Errorf("skipped on a running video: err = %v, want ErrWrongState", err)
	}
	if err := s.FinishVideo(ctx, v.ID, "done", "m", 0.4, "f.mp4", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishVideo(ctx, v.ID, "failed", "", 0, "", "late"); !errors.Is(err, store.ErrWrongState) {
		t.Errorf("failing a done video: err = %v, want ErrWrongState", err)
	}
}

func TestNeverStartedVideoDoesNotCountTowardCap(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	b, sc := oneScript(t, s, 1)
	v, _ := createVideo(t, s, sc.ID, "mock", 0.75)
	// Fails before starting (vendor not set up): nothing was spent.
	if err := s.FinishVideo(ctx, v.ID, "failed", "", 0, "", "not set up"); err != nil {
		t.Fatal(err)
	}
	if spend, _ := s.BriefSpendUSD(ctx, b.ID); spend != 0 {
		t.Errorf("spend = %v, want 0 for a video that never started", spend)
	}
	// A started video that fails still counts its estimate.
	v2, _ := createVideo(t, s, sc.ID, "mock", 0.75)
	s.StartVideo(ctx, v2.ID)
	s.FinishVideo(ctx, v2.ID, "failed", "", 0, "", "vendor down")
	if spend, _ := s.BriefSpendUSD(ctx, b.ID); spend != 0.75 {
		t.Errorf("spend = %v, want 0.75", spend)
	}
}

func TestFailStuckVideos(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	_, sc := oneScript(t, s, 0)
	old, _ := createVideo(t, s, sc.ID, "old", 0.5)
	fresh, _ := createVideo(t, s, sc.ID, "fresh", 0.5)
	s.StartVideo(ctx, old.ID)
	s.StartVideo(ctx, fresh.ID)
	if _, err := s.Pool.Exec(ctx, `UPDATE videos SET started_at = now() - interval '2 hours' WHERE id = $1`, old.ID); err != nil {
		t.Fatal(err)
	}
	n, err := s.FailStuckVideos(ctx, time.Hour)
	if err != nil || n < 1 {
		t.Fatalf("swept %d, %v", n, err)
	}
	if v, _ := s.GetVideo(ctx, old.ID); v.Status != "failed" || !strings.Contains(v.Error, "interrupted") {
		t.Errorf("old video = %+v", v)
	}
	if v, _ := s.GetVideo(ctx, fresh.ID); v.Status != "running" {
		t.Errorf("fresh video = %+v, want still running", v)
	}
}

func TestFaceImageNameValidated(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	for _, bad := range []string{"../outside.png", `C:\Users\someone\face.png`, "/srv/face.png", "face.txt", "notes"} {
		in := store.CreatorInput{Name: unique("Bad"), Niche: "x", VendorSettings: vendor.Settings{InfiniteTalk: vendor.InfiniteTalkSettings{FaceImage: bad}}}
		if _, err := s.CreateCreator(ctx, in); err == nil || !strings.Contains(err.Error(), "face image") {
			t.Errorf("face image %q: err = %v, want a face image problem", bad, err)
		}
	}
	in := store.CreatorInput{Name: unique("Good"), Niche: "x", VendorSettings: vendor.Settings{InfiniteTalk: vendor.InfiniteTalkSettings{FaceImage: "nova.png"}}}
	if _, err := s.CreateCreator(ctx, in); err != nil {
		t.Errorf("nova.png: %v", err)
	}
}
