package web_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ugc-agency/internal/dbtest"
	"ugc-agency/internal/jobs"
	"ugc-agency/internal/scriptgen"
	"ugc-agency/internal/store"
	"ugc-agency/internal/vendor"
	"ugc-agency/internal/web"
)

var seq atomic.Int64

func unique(p string) string { return fmt.Sprintf("%s-%d", p, seq.Add(1)) }

func TestTemplatesParse(t *testing.T) {
	if _, err := web.New(nil, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
}

func TestCrossSiteFormPostRefused(t *testing.T) {
	srv, err := web.New(nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/briefs/1/videos", strings.NewReader("vendor=mock"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site POST got %d, want 403", rec.Code)
	}
}

type fakeVendor struct{}

func (fakeVendor) Name() string                       { return "fake" }
func (fakeVendor) EstimateUSD(vendor.Request) float64 { return 0.5 }
func (fakeVendor) Generate(_ context.Context, r vendor.Request) (vendor.Result, error) {
	os.MkdirAll(filepath.Dir(r.OutPath), 0o755)
	return vendor.Result{Model: "fake-1", CostUSD: 0.4}, os.WriteFile(r.OutPath, []byte("mp4"), 0o644)
}

func factory(_ context.Context, name string, _ vendor.Settings) (vendor.Generator, error) {
	if name == "fake" {
		return fakeVendor{}, nil
	}
	return nil, errors.New(name + " is not set up: missing environment variable(s): [KEY]")
}

// app is a running server backed by the test database and a real job runner.
type app struct {
	t      *testing.T
	url    string
	store  *store.Store
	client *http.Client
}

func newApp(t *testing.T) app {
	t.Helper()
	pool := dbtest.Pool(t, "web")
	s := store.New(pool)
	jc, err := jobs.NewClient(pool, jobs.Config{Store: s, Writer: scriptgen.Template{}, Source: "template", Vendors: factory, OutDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := jc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, done := context.WithTimeout(ctx, 10*time.Second)
		defer done()
		jc.Stop(c)
	})
	srv, err := web.New(s, jc, factory, []string{"fake", "heygen"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	// Don't follow redirects, so tests can check where a form sends them.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return app{t: t, url: ts.URL, store: s, client: client}
}

func (a app) get(path string) (int, string) {
	a.t.Helper()
	resp, err := a.client.Get(a.url + path)
	if err != nil {
		a.t.Fatal(err)
	}
	defer resp.Body.Close()
	var b strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		b.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return resp.StatusCode, b.String()
}

// post submits a form the way a browser on the same site would.
func (a app) post(path string, form url.Values) *http.Response {
	a.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, a.url+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	resp, err := a.client.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

func (a app) createCreator(name string) store.Creator {
	a.t.Helper()
	resp := a.post("/creators", url.Values{"name": {name}, "niche": {"Smart home"}, "active": {"on"}, "size": {"720p"}, "voice_id": {"v1"}})
	if resp.StatusCode != http.StatusSeeOther {
		a.t.Fatalf("create creator: %d", resp.StatusCode)
	}
	list, _ := a.store.ListCreators(context.Background())
	for _, c := range list {
		if c.Name == name {
			return c
		}
	}
	a.t.Fatalf("creator %s not saved", name)
	return store.Creator{}
}

func TestCreatorPages(t *testing.T) {
	a := newApp(t)
	name := unique("Nova")
	c := a.createCreator(name)
	if c.VendorSettings.InfiniteTalk.VoiceID != "v1" || !c.Active {
		t.Errorf("creator settings not saved: %+v", c)
	}
	if code, body := a.get("/creators"); code != 200 || !strings.Contains(body, name) {
		t.Errorf("list: %d, missing %s", code, name)
	}
	if code, body := a.get(fmt.Sprintf("/creators/%d", c.ID)); code != 200 || !strings.Contains(body, `value="v1"`) {
		t.Errorf("edit form: %d", code)
	}

	// Empty form: shown again with the problems.
	resp := a.post("/creators", url.Values{"name": {""}, "niche": {""}})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("invalid creator got %d, want 422", resp.StatusCode)
	}

	// Update.
	resp = a.post(fmt.Sprintf("/creators/%d", c.ID), url.Values{"name": {name}, "niche": {"Tech"}, "size": {"480p"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("update: %d", resp.StatusCode)
	}
	got, _ := a.store.GetCreator(context.Background(), c.ID)
	if got.Niche != "Tech" || got.Active || got.VendorSettings.InfiniteTalk.Size != "480p" {
		t.Errorf("after update: %+v", got)
	}

	if code, _ := a.get("/creators/999999"); code != 404 {
		t.Errorf("missing creator got %d, want 404", code)
	}
}

func TestBriefFlow(t *testing.T) {
	ctx := context.Background()
	a := newApp(t)
	c := a.createCreator(unique("Nova"))
	client := unique("Example Home")

	// Invalid brief: no claims, bad length.
	resp := a.post("/briefs", url.Values{"client": {client}, "product": {"Plug"}, "creator_id": {fmt.Sprint(c.ID)},
		"claims": {""}, "variants": {"3"}, "seconds": {"999"}, "aspect_ratio": {"9:16"}, "max_usd": {"5"}})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("invalid brief got %d, want 422", resp.StatusCode)
	}

	resp = a.post("/briefs", url.Values{"client": {client}, "product": {"Smart Plug Mini"}, "creator_id": {fmt.Sprint(c.ID)},
		"facts": {"Works with 2.4 GHz Wi-Fi\n"}, "claims": {"works with the app on iPhone and Android\nset schedules and timers"},
		"approved_by": {"Dana"}, "variants": {"2"}, "seconds": {"30"}, "aspect_ratio": {"9:16"}, "max_usd": {"$0.75"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("create brief: %d", resp.StatusCode)
	}
	loc, _ := resp.Location()
	var id int64
	if _, err := fmt.Sscanf(loc.Path, "/briefs/%d", &id); err != nil {
		t.Fatalf("redirect %s: %v", loc, err)
	}
	b, err := a.store.GetBrief(ctx, id)
	if err != nil || len(b.Claims) != 2 || b.Claims[1].ID != "c2" || b.MaxUSD != 0.75 {
		t.Fatalf("brief = %+v, %v", b, err)
	}
	code, body := a.get(loc.Path)
	if code != 200 || !strings.Contains(body, "set schedules and timers") || !strings.Contains(body, "Write 2 scripts") {
		t.Fatalf("brief page: %d", code)
	}

	// Write scripts and wait for the job.
	if resp := a.post(fmt.Sprintf("/briefs/%d/scripts", id), nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("write scripts: %d", resp.StatusCode)
	}
	waitFor(t, func() bool {
		s, _ := a.store.ListScripts(ctx, id)
		return len(s) == 2
	})
	if _, body := a.get(fmt.Sprintf("/briefs/%d/activity", id)); !strings.Contains(body, "Passed") {
		t.Error("activity doesn't show passed scripts")
	}

	// A vendor that isn't set up: the reason is shown, nothing queued.
	resp = a.post(fmt.Sprintf("/briefs/%d/videos", id), url.Values{"vendor": {"heygen"}})
	loc, _ = resp.Location()
	if !strings.Contains(loc.Query().Get("msg"), "not set up") {
		t.Errorf("unset vendor message = %q", loc.Query().Get("msg"))
	}
	// An unknown vendor is refused.
	resp = a.post(fmt.Sprintf("/briefs/%d/videos", id), url.Values{"vendor": {"nope"}})
	loc, _ = resp.Location()
	if loc.Query().Get("msg") != "Choose a vendor" {
		t.Errorf("unknown vendor message = %q", loc.Query().Get("msg"))
	}

	// Real queue: 2 videos at $0.50 estimate within a $0.75 cap: 1 made, 1 skipped.
	resp = a.post(fmt.Sprintf("/briefs/%d/videos", id), url.Values{"vendor": {"fake"}})
	loc, _ = resp.Location()
	if loc.Query().Get("msg") != "Queued 2 video(s) with fake" {
		t.Errorf("queue message = %q", loc.Query().Get("msg"))
	}
	waitFor(t, func() bool {
		vids, _ := a.store.ListVideos(ctx, id)
		finished := 0
		for _, v := range vids {
			if v.Status == "done" || v.Status == "skipped" {
				finished++
			}
		}
		return finished == 2
	})
	_, body = a.get(fmt.Sprintf("/briefs/%d/activity", id))
	if !strings.Contains(body, "skipped") || !strings.Contains(body, "done") || !strings.Contains(body, "$0.50 of $0.75 cap") {
		t.Errorf("activity after videos is missing statuses or spend")
	}
	if code, _ := a.get("/briefs"); code != 200 {
		t.Errorf("briefs list: %d", code)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestOnlyLocalHostNamesAnswered(t *testing.T) {
	srv, err := web.New(nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	cases := []struct {
		host string
		want int
	}{
		// A rebinding attack arrives with the attacker's domain as Host, and
		// a "same-origin" Sec-Fetch-Site because the page shares that origin.
		{"evil.example:8080", http.StatusForbidden},
		{"192.168.1.20:8080", http.StatusForbidden},
		{"127.0.0.1:8080", http.StatusSeeOther},
		{"localhost:8080", http.StatusSeeOther},
		{"[::1]:8080", http.StatusSeeOther},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodGet, "http://"+c.host+"/", nil)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("Host %s: got %d, want %d", c.host, rec.Code, c.want)
		}
	}
	// The same for a form post that would spend money.
	req := httptest.NewRequest(http.MethodPost, "http://evil.example:8080/briefs/1/videos", strings.NewReader("vendor=mock"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("rebinding POST: got %d, want 403", rec.Code)
	}
}
