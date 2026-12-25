// Package web is the internal production tool: creator profiles, brief
// intake, and a brief page to write scripts and queue videos. Pages are
// server-rendered and work as plain forms; htmx, if present under static/,
// adds live refresh of a brief's activity.
package web

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"ugc-agency/internal/core"
	"ugc-agency/internal/jobs"
	"ugc-agency/internal/store"
	"ugc-agency/internal/vendor"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// Server serves the internal tool.
type Server struct {
	Store   *store.Store
	Jobs    *river.Client[pgx.Tx]
	Vendors jobs.VendorFactory
	// VendorNames are offered on the brief page's video form.
	VendorNames []string
	Logger      *slog.Logger

	pages map[string]*template.Template
}

// New parses the templates and returns a ready Server.
func New(s *store.Store, jobClient *river.Client[pgx.Tx], vendors jobs.VendorFactory, vendorNames []string, logger *slog.Logger) (*Server, error) {
	if logger == nil {
		logger = slog.Default()
	}
	srv := &Server{Store: s, Jobs: jobClient, Vendors: vendors, VendorNames: vendorNames, Logger: logger, pages: map[string]*template.Template{}}
	_, htmxErr := fs.Stat(staticFS, "static/htmx.min.js")
	hasHTMX := htmxErr == nil
	funcs := template.FuncMap{
		"usd":  func(f float64) string { return fmt.Sprintf("$%.2f", f) },
		"join": strings.Join,
		// htmx reports whether static/htmx.min.js is bundled; pages work
		// without it and only lose live refresh.
		"htmx": func() bool { return hasHTMX },
	}
	base, err := template.New("layout.html").Funcs(funcs).ParseFS(templateFS, "templates/layout.html")
	if err != nil {
		return nil, err
	}
	pages := map[string][]string{
		"creators":     {"creators.html"},
		"creator_form": {"creator_form.html"},
		"briefs":       {"briefs.html"},
		"brief_form":   {"brief_form.html"},
		"brief":        {"brief.html", "activity.html"},
		"activity":     {"activity.html"},
	}
	for page, files := range pages {
		t := template.Must(base.Clone())
		for _, f := range files {
			if _, err := t.ParseFS(templateFS, "templates/"+f); err != nil {
				return nil, fmt.Errorf("template %s: %w", f, err)
			}
		}
		srv.pages[page] = t
	}
	return srv, nil
}

// Handler returns the routes behind two guards: requests must be addressed
// to this computer by name (localhost, 127.0.0.1 or ::1), and Go's
// cross-origin protection refuses form posts from other sites. Together they
// stop a website open in the same browser, including one that points its own
// domain at 127.0.0.1 (DNS rebinding), from reading pages or spending money.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/briefs", http.StatusSeeOther) })
	mux.HandleFunc("GET /creators", s.listCreators)
	mux.HandleFunc("GET /creators/new", s.newCreator)
	mux.HandleFunc("POST /creators", s.createCreator)
	mux.HandleFunc("GET /creators/{id}", s.editCreator)
	mux.HandleFunc("POST /creators/{id}", s.updateCreator)
	mux.HandleFunc("GET /briefs", s.listBriefs)
	mux.HandleFunc("GET /briefs/new", s.newBrief)
	mux.HandleFunc("POST /briefs", s.createBrief)
	mux.HandleFunc("GET /briefs/{id}", s.showBrief)
	mux.HandleFunc("GET /briefs/{id}/activity", s.briefActivity)
	mux.HandleFunc("POST /briefs/{id}/scripts", s.writeScripts)
	mux.HandleFunc("POST /briefs/{id}/videos", s.makeVideos)
	static, _ := fs.Sub(staticFS, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	return localOnly(http.NewCrossOriginProtection().Handler(mux))
}

// localOnly refuses requests whose Host header isn't a loopback name.
func localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		host = strings.Trim(host, "[]")
		if ip := net.ParseIP(host); !strings.EqualFold(host, "localhost") && (ip == nil || !ip.IsLoopback()) {
			http.Error(w, "This tool only answers requests addressed to localhost or 127.0.0.1.", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ---- Creators ----

type creatorForm struct {
	ID       int64
	Input    store.CreatorInput
	Bucket   string
	Problems []string
}

func (s *Server) listCreators(w http.ResponseWriter, r *http.Request) {
	list, err := s.Store.ListCreators(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "creators", map[string]any{"Creators": list, "Msg": r.URL.Query().Get("msg")})
}

func (s *Server) newCreator(w http.ResponseWriter, r *http.Request) {
	in := store.CreatorInput{Active: true}
	in.VendorSettings.InfiniteTalk = vendor.InfiniteTalkSettings{VoiceModel: "eleven_v4", Size: "720p"}
	s.render(w, "creator_form", creatorForm{Input: in, Bucket: "ugc-bakeoff"})
}

func (s *Server) editCreator(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	c, err := s.Store.GetCreator(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "creator_form", creatorForm{ID: c.ID, Bucket: c.VendorSettings.R2.Bucket, Input: store.CreatorInput{
		Name: c.Name, Niche: c.Niche, Voice: c.Voice, Look: c.Look, VendorSettings: c.VendorSettings, Active: c.Active,
	}})
}

func creatorInput(r *http.Request) (store.CreatorInput, []string) {
	f := r.PostForm
	var problems []string
	rate, err := parseFloat(f.Get("voice_usd_per_1k_chars"))
	if err != nil {
		problems = append(problems, "voice cost per 1,000 characters must be a number")
	}
	in := store.CreatorInput{
		Name: f.Get("name"), Niche: f.Get("niche"), Voice: f.Get("voice"), Look: f.Get("look"),
		Active: f.Get("active") == "on",
		VendorSettings: vendor.Settings{
			InfiniteTalk: vendor.InfiniteTalkSettings{
				FaceImage: strings.TrimSpace(f.Get("face_image")), VoiceID: strings.TrimSpace(f.Get("voice_id")),
				VoiceModel: strings.TrimSpace(f.Get("voice_model")), Size: f.Get("size"), VoiceUSDPer1KChars: rate,
			},
			R2: vendor.R2Settings{Bucket: strings.TrimSpace(f.Get("r2_bucket"))},
		},
	}
	return in, problems
}

func (s *Server) createCreator(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	in, problems := creatorInput(r)
	if len(problems) == 0 {
		c, err := s.Store.CreateCreator(r.Context(), in)
		if err == nil {
			s.redirect(w, r, "/creators", "Added "+c.Name)
			return
		}
		if problems = validation(err); problems == nil {
			s.fail(w, err)
			return
		}
	}
	w.WriteHeader(http.StatusUnprocessableEntity)
	s.render(w, "creator_form", creatorForm{Input: in, Bucket: in.VendorSettings.R2.Bucket, Problems: problems})
}

func (s *Server) updateCreator(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	in, problems := creatorInput(r)
	if len(problems) == 0 {
		c, err := s.Store.UpdateCreator(r.Context(), id, in)
		if err == nil {
			s.redirect(w, r, "/creators", "Saved "+c.Name)
			return
		}
		if problems = validation(err); problems == nil {
			s.fail(w, err)
			return
		}
	}
	w.WriteHeader(http.StatusUnprocessableEntity)
	s.render(w, "creator_form", creatorForm{ID: id, Input: in, Bucket: in.VendorSettings.R2.Bucket, Problems: problems})
}

// ---- Briefs ----

type briefForm struct {
	Creators []store.Creator
	Values   url.Values
	Problems []string
}

func (s *Server) listBriefs(w http.ResponseWriter, r *http.Request) {
	list, err := s.Store.ListBriefs(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "briefs", map[string]any{"Briefs": list, "Msg": r.URL.Query().Get("msg")})
}

func (s *Server) newBrief(w http.ResponseWriter, r *http.Request) {
	creators, err := s.Store.ListCreators(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "brief_form", briefForm{Creators: creators, Values: url.Values{
		"variants": {"3"}, "seconds": {"30"}, "aspect_ratio": {"9:16"}, "max_usd": {"5"},
	}})
}

// briefInput reads the brief form. Claims are one per line; each gets the
// code c1, c2, ... in order, which scripts use to cite them.
func briefInput(f url.Values) (store.BriefInput, []string) {
	var problems []string
	num := func(name, label string) int {
		n, err := strconv.Atoi(strings.TrimSpace(f.Get(name)))
		if err != nil {
			problems = append(problems, label+" must be a whole number")
		}
		return n
	}
	creatorID, err := strconv.ParseInt(f.Get("creator_id"), 10, 64)
	if err != nil {
		problems = append(problems, "choose a creator")
	}
	maxUSD, err := parseFloat(f.Get("max_usd"))
	if err != nil {
		problems = append(problems, "spending cap must be a number")
	}
	in := store.BriefInput{
		ClientName: f.Get("client"), CreatorID: creatorID, Product: f.Get("product"),
		Facts: lines(f.Get("facts")), ApprovedBy: strings.TrimSpace(f.Get("approved_by")),
		Variants: num("variants", "variants"), Seconds: num("seconds", "length"),
		AspectRatio: f.Get("aspect_ratio"), MaxUSD: maxUSD,
	}
	for i, text := range lines(f.Get("claims")) {
		in.Claims = append(in.Claims, core.Claim{ID: fmt.Sprintf("c%d", i+1), Text: text})
	}
	return in, problems
}

func (s *Server) createBrief(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	in, problems := briefInput(r.PostForm)
	if len(problems) == 0 {
		b, err := s.Store.CreateBrief(r.Context(), in)
		if err == nil {
			s.redirect(w, r, fmt.Sprintf("/briefs/%d", b.ID), "Brief created")
			return
		}
		if problems = validation(err); problems == nil {
			s.fail(w, err)
			return
		}
	}
	creators, err := s.Store.ListCreators(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusUnprocessableEntity)
	s.render(w, "brief_form", briefForm{Creators: creators, Values: r.PostForm, Problems: problems})
}

type activity struct {
	Brief    store.Brief
	Scripts  []store.Script
	Videos   []store.Video
	SpentUSD float64
}

func (s *Server) loadActivity(ctx context.Context, id int64) (activity, error) {
	b, err := s.Store.GetBrief(ctx, id)
	if err != nil {
		return activity{}, err
	}
	scripts, err := s.Store.ListScripts(ctx, id)
	if err != nil {
		return activity{}, err
	}
	videos, err := s.Store.ListVideos(ctx, id)
	if err != nil {
		return activity{}, err
	}
	spent, err := s.Store.BriefSpendUSD(ctx, id)
	return activity{Brief: b, Scripts: scripts, Videos: videos, SpentUSD: spent}, err
}

func (s *Server) showBrief(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	a, err := s.loadActivity(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, "brief", map[string]any{"A": a, "Vendors": s.VendorNames, "Msg": r.URL.Query().Get("msg")})
}

func (s *Server) briefActivity(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	a, err := s.loadActivity(r.Context(), id)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.renderTemplate(w, "activity", "activity", a)
}

func (s *Server) writeScripts(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	if _, err := s.Store.GetBrief(r.Context(), id); err != nil {
		s.fail(w, err)
		return
	}
	queued, err := jobs.EnqueueWriteScripts(r.Context(), s.Jobs, id)
	if err != nil {
		s.fail(w, err)
		return
	}
	msg := "Writing scripts…"
	if !queued {
		msg = "Scripts are already being written for this brief."
	}
	s.redirect(w, r, fmt.Sprintf("/briefs/%d", id), msg)
}

func (s *Server) makeVideos(w http.ResponseWriter, r *http.Request) {
	id, ok := s.pathID(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	name := r.PostForm.Get("vendor")
	known := false
	for _, v := range s.VendorNames {
		known = known || v == name
	}
	if !known {
		s.redirect(w, r, fmt.Sprintf("/briefs/%d", id), "Choose a vendor")
		return
	}
	n, existing, err := jobs.EnqueueVideos(r.Context(), s.Store, s.Jobs, s.Vendors, id, name)
	if errors.Is(err, store.ErrNotFound) {
		s.fail(w, err)
		return
	}
	if err != nil {
		// Usually a vendor that isn't set up: show why on the brief page.
		s.redirect(w, r, fmt.Sprintf("/briefs/%d", id), "Couldn't queue videos: "+err.Error())
		return
	}
	msg := fmt.Sprintf("Queued %d video(s) with %s", n, name)
	if existing > 0 {
		msg += fmt.Sprintf("; %d script(s) already had one and were skipped", existing)
	}
	s.redirect(w, r, fmt.Sprintf("/briefs/%d", id), msg)
}

// ---- Helpers ----

func (s *Server) render(w http.ResponseWriter, page string, data any) {
	s.renderTemplate(w, page, "layout.html", data)
}

func (s *Server) renderTemplate(w http.ResponseWriter, page, name string, data any) {
	t, ok := s.pages[page]
	if !ok {
		s.fail(w, fmt.Errorf("no template %q", page))
		return
	}
	var buf strings.Builder
	if err := t.ExecuteTemplate(&buf, name, data); err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, buf.String())
}

func (s *Server) redirect(w http.ResponseWriter, r *http.Request, path, msg string) {
	if msg != "" {
		path += "?msg=" + url.QueryEscape(msg)
	}
	http.Redirect(w, r, path, http.StatusSeeOther)
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	s.Logger.Error("request failed", "err", err)
	http.Error(w, "Something went wrong; see the server log.", http.StatusInternalServerError)
}

func (s *Server) pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "Not found", http.StatusNotFound)
		return 0, false
	}
	return id, true
}

func validation(err error) []string {
	var ve *store.ValidationError
	if errors.As(err, &ve) {
		return ve.Problems
	}
	return nil
}

func lines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

func parseFloat(s string) (float64, error) {
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "$"))
	if s == "" {
		return 0, nil
	}
	return strconv.ParseFloat(s, 64)
}
