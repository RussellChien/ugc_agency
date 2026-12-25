// Package store reads and writes the app's tables. Callers get plain structs;
// SQL stays here.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"ugc-agency/internal/core"
	"ugc-agency/internal/vendor"
)

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not found")

// Store wraps the connection pool.
type Store struct {
	Pool *pgxpool.Pool
}

// New returns a Store on pool.
func New(pool *pgxpool.Pool) *Store { return &Store{Pool: pool} }

func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// ---- Creators ----

// Creator is one AI creator persona.
type Creator struct {
	ID             int64
	Name           string
	Niche          string
	Voice          string
	Look           string
	VendorSettings vendor.Settings
	Active         bool
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// Core returns the creator as the pipeline's core type.
func (c Creator) Core() core.Creator {
	return core.Creator{Name: c.Name, Niche: c.Niche, Voice: c.Voice, Look: c.Look}
}

// CreatorInput is what a person fills in for a creator.
type CreatorInput struct {
	Name, Niche, Voice, Look string
	VendorSettings           vendor.Settings
	Active                   bool
}

func (in CreatorInput) validate() error {
	var p []string
	if strings.TrimSpace(in.Name) == "" {
		p = append(p, "name is required")
	}
	if strings.TrimSpace(in.Niche) == "" {
		p = append(p, "niche is required")
	}
	if err := vendor.CheckFaceImageName(in.VendorSettings.InfiniteTalk.FaceImage); err != nil {
		p = append(p, err.Error())
	}
	if len(p) > 0 {
		return &ValidationError{Problems: p}
	}
	return nil
}

const creatorCols = `id, name, niche, voice, look, vendor_settings, active, created_at, updated_at`

func scanCreator(row pgx.Row) (Creator, error) {
	var c Creator
	var settings []byte
	if err := row.Scan(&c.ID, &c.Name, &c.Niche, &c.Voice, &c.Look, &settings, &c.Active, &c.CreatedAt, &c.UpdatedAt); err != nil {
		return Creator{}, notFound(err)
	}
	if err := json.Unmarshal(settings, &c.VendorSettings); err != nil {
		return Creator{}, fmt.Errorf("creator %d vendor settings: %w", c.ID, err)
	}
	return c, nil
}

// CreateCreator adds a creator.
func (s *Store) CreateCreator(ctx context.Context, in CreatorInput) (Creator, error) {
	if err := in.validate(); err != nil {
		return Creator{}, err
	}
	settings, err := json.Marshal(in.VendorSettings)
	if err != nil {
		return Creator{}, err
	}
	row := s.Pool.QueryRow(ctx, `INSERT INTO creators (name, niche, voice, look, vendor_settings, active)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING `+creatorCols,
		strings.TrimSpace(in.Name), strings.TrimSpace(in.Niche), in.Voice, in.Look, settings, in.Active)
	c, err := scanCreator(row)
	return c, uniqueErr(err, "a creator with that name already exists")
}

// UpdateCreator replaces a creator's details.
func (s *Store) UpdateCreator(ctx context.Context, id int64, in CreatorInput) (Creator, error) {
	if err := in.validate(); err != nil {
		return Creator{}, err
	}
	settings, err := json.Marshal(in.VendorSettings)
	if err != nil {
		return Creator{}, err
	}
	row := s.Pool.QueryRow(ctx, `UPDATE creators
		SET name = $2, niche = $3, voice = $4, look = $5, vendor_settings = $6, active = $7, updated_at = now()
		WHERE id = $1 RETURNING `+creatorCols,
		id, strings.TrimSpace(in.Name), strings.TrimSpace(in.Niche), in.Voice, in.Look, settings, in.Active)
	c, err := scanCreator(row)
	return c, uniqueErr(err, "a creator with that name already exists")
}

// GetCreator returns one creator.
func (s *Store) GetCreator(ctx context.Context, id int64) (Creator, error) {
	return scanCreator(s.Pool.QueryRow(ctx, `SELECT `+creatorCols+` FROM creators WHERE id = $1`, id))
}

// ListCreators returns all creators, active first, then by name.
func (s *Store) ListCreators(ctx context.Context) ([]Creator, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+creatorCols+` FROM creators ORDER BY active DESC, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Creator
	for rows.Next() {
		c, err := scanCreator(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ---- Briefs and claims ----

// Brief is one piece of client work, with its approved claims.
type Brief struct {
	ID          int64
	ClientID    int64
	ClientName  string
	Creator     Creator
	Product     string
	Facts       []string
	Claims      []core.Claim
	Variants    int
	Seconds     int
	AspectRatio string
	MaxUSD      float64
	Status      string
	CreatedAt   time.Time
}

// Core returns the brief as the pipeline's core type, for script writing and
// rule checks.
func (b Brief) Core() core.Brief {
	return core.Brief{
		Brand:          b.ClientName,
		Product:        b.Product,
		Facts:          b.Facts,
		ApprovedClaims: b.Claims,
		Creator:        b.Creator.Core(),
		Variants:       b.Variants,
		Seconds:        b.Seconds,
		AspectRatio:    b.AspectRatio,
	}
}

// BriefInput is what a person fills in for a brief.
type BriefInput struct {
	ClientName  string
	CreatorID   int64
	Product     string
	Facts       []string
	Claims      []core.Claim
	ApprovedBy  string
	Variants    int
	Seconds     int
	AspectRatio string
	MaxUSD      float64
}

// CreateBrief adds a brief and its claims in one transaction, creating the
// client if it is new. The brief must pass the same rules as a brief file.
func (s *Store) CreateBrief(ctx context.Context, in BriefInput) (Brief, error) {
	creator, err := s.GetCreator(ctx, in.CreatorID)
	if errors.Is(err, ErrNotFound) {
		return Brief{}, &ValidationError{Problems: []string{"choose a creator"}}
	} else if err != nil {
		return Brief{}, err
	}
	in.ClientName = strings.TrimSpace(in.ClientName)
	var problems []string
	if in.ClientName == "" {
		problems = append(problems, "client is required")
	}
	if in.MaxUSD < 0 {
		problems = append(problems, "spending cap can't be negative")
	}
	cb := core.Brief{
		Brand: in.ClientName, Product: strings.TrimSpace(in.Product), Facts: in.Facts,
		ApprovedClaims: in.Claims, Creator: creator.Core(),
		Variants: in.Variants, Seconds: in.Seconds, AspectRatio: in.AspectRatio,
	}
	if err := cb.Validate(); err != nil {
		problems = append(problems, strings.Split(err.Error(), "; ")...)
	}
	if len(problems) > 0 {
		return Brief{}, &ValidationError{Problems: problems}
	}

	var id int64
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var clientID int64
		if err := tx.QueryRow(ctx, `INSERT INTO clients (name) VALUES ($1)
			ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name RETURNING id`, in.ClientName).Scan(&clientID); err != nil {
			return err
		}
		facts := in.Facts
		if facts == nil {
			facts = []string{}
		}
		if err := tx.QueryRow(ctx, `INSERT INTO briefs (client_id, creator_id, product, facts, variants, seconds, aspect_ratio, max_usd)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING id`,
			clientID, in.CreatorID, cb.Product, facts, in.Variants, in.Seconds, in.AspectRatio, in.MaxUSD).Scan(&id); err != nil {
			return err
		}
		for _, c := range in.Claims {
			if _, err := tx.Exec(ctx, `INSERT INTO claims (brief_id, code, text, approved_by) VALUES ($1, $2, $3, $4)`,
				id, c.ID, c.Text, in.ApprovedBy); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Brief{}, err
	}
	return s.GetBrief(ctx, id)
}

// GetBrief returns a brief with its client, creator and claims.
func (s *Store) GetBrief(ctx context.Context, id int64) (Brief, error) {
	var b Brief
	var creatorID int64
	err := s.Pool.QueryRow(ctx, `SELECT b.id, b.client_id, c.name, b.creator_id, b.product, b.facts,
			b.variants, b.seconds, b.aspect_ratio, b.max_usd::float8, b.status, b.created_at
		FROM briefs b JOIN clients c ON c.id = b.client_id WHERE b.id = $1`, id).
		Scan(&b.ID, &b.ClientID, &b.ClientName, &creatorID, &b.Product, &b.Facts,
			&b.Variants, &b.Seconds, &b.AspectRatio, &b.MaxUSD, &b.Status, &b.CreatedAt)
	if err != nil {
		return Brief{}, notFound(err)
	}
	if b.Creator, err = s.GetCreator(ctx, creatorID); err != nil {
		return Brief{}, err
	}
	rows, err := s.Pool.Query(ctx, `SELECT code, text FROM claims WHERE brief_id = $1 ORDER BY id`, id)
	if err != nil {
		return Brief{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var c core.Claim
		if err := rows.Scan(&c.ID, &c.Text); err != nil {
			return Brief{}, err
		}
		b.Claims = append(b.Claims, c)
	}
	return b, rows.Err()
}

// BriefSummary is one row of the briefs list.
type BriefSummary struct {
	ID          int64
	ClientName  string
	CreatorName string
	Product     string
	Status      string
	Scripts     int
	Videos      int
	CreatedAt   time.Time
}

// ListBriefs returns briefs, newest first.
func (s *Store) ListBriefs(ctx context.Context) ([]BriefSummary, error) {
	rows, err := s.Pool.Query(ctx, `SELECT b.id, cl.name, cr.name, b.product, b.status,
			(SELECT count(*) FROM scripts s WHERE s.brief_id = b.id),
			(SELECT count(*) FROM videos v JOIN scripts s ON s.id = v.script_id WHERE s.brief_id = b.id),
			b.created_at
		FROM briefs b JOIN clients cl ON cl.id = b.client_id JOIN creators cr ON cr.id = b.creator_id
		ORDER BY b.created_at DESC, b.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BriefSummary
	for rows.Next() {
		var r BriefSummary
		if err := rows.Scan(&r.ID, &r.ClientName, &r.CreatorName, &r.Product, &r.Status, &r.Scripts, &r.Videos, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ---- Scripts ----

// Script is one stored script with its rule-check result.
type Script struct {
	ID        int64
	BriefID   int64
	Script    core.Script
	Source    string
	Problems  []string
	CreatedAt time.Time
}

// Usable reports whether the script passed every rule check.
func (s Script) Usable() bool { return len(s.Problems) == 0 }

// AddScripts stores scripts for a brief, each with its rule-check problems.
func (s *Store) AddScripts(ctx context.Context, briefID int64, source string, scripts []core.Script, problems [][]string) ([]Script, error) {
	if len(problems) != len(scripts) {
		return nil, fmt.Errorf("AddScripts: %d scripts but %d problem lists", len(scripts), len(problems))
	}
	var out []Script
	err := pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var err error
		out, err = s.AddScriptsTx(ctx, tx, briefID, source, scripts, problems)
		return err
	})
	return out, err
}

// AddScriptsTx is AddScripts inside the caller's transaction, so the scripts
// and the job that wrote them can be committed together.
func (s *Store) AddScriptsTx(ctx context.Context, tx pgx.Tx, briefID int64, source string, scripts []core.Script, problems [][]string) ([]Script, error) {
	if len(problems) != len(scripts) {
		return nil, fmt.Errorf("AddScripts: %d scripts but %d problem lists", len(scripts), len(problems))
	}
	var out []Script
	{
		for i, sc := range scripts {
			p := problems[i]
			if p == nil {
				p = []string{}
			}
			codes := sc.ClaimIDs
			if codes == nil {
				codes = []string{}
			}
			row := Script{BriefID: briefID, Script: sc, Source: source, Problems: p}
			if err := tx.QueryRow(ctx, `INSERT INTO scripts (brief_id, hook, body, cta, claim_codes, source, problems)
				VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id, created_at`,
				briefID, sc.Hook, sc.Body, sc.CTA, codes, source, p).Scan(&row.ID, &row.CreatedAt); err != nil {
				return nil, err
			}
			out = append(out, row)
		}
	}
	return out, nil
}

const scriptCols = `id, brief_id, hook, body, cta, claim_codes, source, problems, created_at`

func scanScript(row pgx.Row) (Script, error) {
	var s Script
	err := row.Scan(&s.ID, &s.BriefID, &s.Script.Hook, &s.Script.Body, &s.Script.CTA, &s.Script.ClaimIDs, &s.Source, &s.Problems, &s.CreatedAt)
	return s, notFound(err)
}

// GetScript returns one script.
func (s *Store) GetScript(ctx context.Context, id int64) (Script, error) {
	return scanScript(s.Pool.QueryRow(ctx, `SELECT `+scriptCols+` FROM scripts WHERE id = $1`, id))
}

// ListScripts returns a brief's scripts in the order they were written.
func (s *Store) ListScripts(ctx context.Context, briefID int64) ([]Script, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+scriptCols+` FROM scripts WHERE brief_id = $1 ORDER BY id`, briefID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Script
	for rows.Next() {
		sc, err := scanScript(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

// ---- Videos ----

// Video is one vendor render of one script.
type Video struct {
	ID          int64
	ScriptID    int64
	Vendor      string
	Model       string
	Status      string
	EstimateUSD float64
	CostUSD     float64
	FilePath    string
	Error       string
	CreatedAt   time.Time
	StartedAt   *time.Time
	FinishedAt  *time.Time
}

const videoCols = `id, script_id, vendor, model, status, estimate_usd::float8, cost_usd::float8, file_path, error, created_at, started_at, finished_at`

func scanVideo(row pgx.Row) (Video, error) {
	var v Video
	err := row.Scan(&v.ID, &v.ScriptID, &v.Vendor, &v.Model, &v.Status, &v.EstimateUSD, &v.CostUSD, &v.FilePath, &v.Error, &v.CreatedAt, &v.StartedAt, &v.FinishedAt)
	return v, notFound(err)
}

// CreateVideo queues a video row inside the caller's transaction, so it can
// be created together with its job. created is false, with no error, when
// the script already has a queued, running or finished video from this
// vendor: queuing again never pays twice for the same video.
func (s *Store) CreateVideo(ctx context.Context, tx pgx.Tx, scriptID int64, vendorName string, estimateUSD float64) (v Video, created bool, err error) {
	v, err = scanVideo(tx.QueryRow(ctx, `INSERT INTO videos (script_id, vendor, estimate_usd) VALUES ($1, $2, $3)
		ON CONFLICT (script_id, vendor) WHERE status IN ('queued', 'running', 'done') DO NOTHING
		RETURNING `+videoCols, scriptID, vendorName, estimateUSD))
	if errors.Is(err, ErrNotFound) {
		return Video{}, false, nil
	}
	return v, err == nil, err
}

// GetVideo returns one video.
func (s *Store) GetVideo(ctx context.Context, id int64) (Video, error) {
	return scanVideo(s.Pool.QueryRow(ctx, `SELECT `+videoCols+` FROM videos WHERE id = $1`, id))
}

// StartVideo moves a queued video to running, unless that would take its
// brief past the brief's spending cap, in which case the video is marked
// skipped with the reason. It locks the brief row while deciding, so videos
// starting at the same time can't both slip under the cap. started is false
// when the video was skipped (reason set) or was not queued (already
// handled, reason empty), so a repeated job never makes a video twice.
func (s *Store) StartVideo(ctx context.Context, id int64) (started bool, reason string, err error) {
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		var status string
		var estimate, maxUSD float64
		var briefID int64
		err := tx.QueryRow(ctx, `SELECT v.status, v.estimate_usd::float8, b.id, b.max_usd::float8
			FROM videos v JOIN scripts s ON s.id = v.script_id JOIN briefs b ON b.id = s.brief_id
			WHERE v.id = $1 FOR UPDATE OF b, v`, id).Scan(&status, &estimate, &briefID, &maxUSD)
		if err != nil {
			return notFound(err)
		}
		if status != "queued" {
			return nil
		}
		if maxUSD > 0 {
			var spent float64
			if err := tx.QueryRow(ctx, spendSQL, briefID).Scan(&spent); err != nil {
				return err
			}
			// Compare in whole hundredths of a cent so float rounding
			// (0.1 + 0.2 > 0.3) can't skip a video that fits exactly.
			if math.Round((spent+estimate)*10000) > math.Round(maxUSD*10000) {
				reason = fmt.Sprintf("skipped: estimated $%.2f would take this brief past its $%.2f cap ($%.2f committed)", estimate, maxUSD, spent)
				_, err := tx.Exec(ctx, `UPDATE videos SET status = 'skipped', error = $2, finished_at = now() WHERE id = $1`, id, reason)
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE videos SET status = 'running', started_at = now() WHERE id = $1`, id); err != nil {
			return err
		}
		started = true
		return nil
	})
	return started, reason, err
}

// ErrWrongState is returned when a video can't move to the requested status
// from the one it is in (for example, finishing a video that was already
// marked failed by the stuck-video sweep).
var ErrWrongState = errors.New("video is not in a state that allows this change")

// FinishVideo records the outcome of a video: done (with model, cost and
// file) or failed (with error) for a running video; failed also for a queued
// video that never started; skipped (with the reason in error) for a queued
// video.
func (s *Store) FinishVideo(ctx context.Context, id int64, status, model string, costUSD float64, filePath, errMsg string) error {
	var from []string
	switch status {
	case "done":
		from = []string{"running"}
	case "failed":
		from = []string{"running", "queued"}
	case "skipped":
		from = []string{"queued"}
	default:
		return fmt.Errorf("FinishVideo: bad status %q", status)
	}
	tag, err := s.Pool.Exec(ctx, `UPDATE videos SET status = $2, model = $3, cost_usd = $4, file_path = $5, error = $6, finished_at = now()
		WHERE id = $1 AND status = ANY($7)`, id, status, model, costUSD, filePath, errMsg, from)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("video %d to %s: %w", id, status, ErrWrongState)
	}
	return nil
}

// FailStuckVideos marks videos that have been running longer than maxAge as
// failed. A video only stays running that long if the process making it
// stopped mid-render, since its job has a shorter time limit. It returns how
// many were marked.
func (s *Store) FailStuckVideos(ctx context.Context, maxAge time.Duration) (int64, error) {
	tag, err := s.Pool.Exec(ctx, `UPDATE videos
		SET status = 'failed', finished_at = now(),
			error = 'interrupted: the worker stopped before this video finished; the vendor may still have billed it'
		WHERE status = 'running' AND started_at < now() - make_interval(secs => $1)`, maxAge.Seconds())
	return tag.RowsAffected(), err
}

// ListVideos returns all videos for a brief's scripts, oldest first.
func (s *Store) ListVideos(ctx context.Context, briefID int64) ([]Video, error) {
	rows, err := s.Pool.Query(ctx, `SELECT `+prefixCols("v.", videoCols)+` FROM videos v JOIN scripts s ON s.id = v.script_id
		WHERE s.brief_id = $1 ORDER BY v.id`, briefID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Video
	for rows.Next() {
		v, err := scanVideo(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// spendSQL totals what a brief's videos have cost or are committed to: for
// each video that started (running, done, or failed after starting), the
// larger of its cost and its estimate (a vendor may report no cost for a
// video it bills, and a failed video may still be billed). Queued, skipped
// and never-started videos count nothing.
const spendSQL = `SELECT coalesce(sum(greatest(v.cost_usd, v.estimate_usd)), 0)::float8
	FROM videos v JOIN scripts s ON s.id = v.script_id
	WHERE s.brief_id = $1 AND v.started_at IS NOT NULL AND v.status IN ('running', 'done', 'failed')`

// BriefSpendUSD is what a brief's videos have cost or are committed to.
func (s *Store) BriefSpendUSD(ctx context.Context, briefID int64) (float64, error) {
	var total float64
	err := s.Pool.QueryRow(ctx, spendSQL, briefID).Scan(&total)
	return total, err
}

// ---- Approvals ----

// Approval is one entry in the append-only approval log.
type Approval struct {
	ID             int64
	SubjectType    string // script or video
	SubjectID      int64
	Decision       string // approved or rejected
	Reviewer       string
	Note           string
	ClaimsSnapshot []core.Claim
	CreatedAt      time.Time
}

// RecordApproval adds an entry to the approval log.
func (s *Store) RecordApproval(ctx context.Context, a Approval) (Approval, error) {
	if strings.TrimSpace(a.Reviewer) == "" {
		return Approval{}, &ValidationError{Problems: []string{"reviewer is required"}}
	}
	snap := a.ClaimsSnapshot
	if snap == nil {
		snap = []core.Claim{}
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return Approval{}, err
	}
	err = s.Pool.QueryRow(ctx, `INSERT INTO approvals (subject_type, subject_id, decision, reviewer, note, claims_snapshot)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING id, created_at`,
		a.SubjectType, a.SubjectID, a.Decision, a.Reviewer, a.Note, data).Scan(&a.ID, &a.CreatedAt)
	return a, err
}

// ListApprovals returns the log for one subject, oldest first.
func (s *Store) ListApprovals(ctx context.Context, subjectType string, subjectID int64) ([]Approval, error) {
	rows, err := s.Pool.Query(ctx, `SELECT id, subject_type, subject_id, decision, reviewer, note, claims_snapshot, created_at
		FROM approvals WHERE subject_type = $1 AND subject_id = $2 ORDER BY id`, subjectType, subjectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Approval
	for rows.Next() {
		var a Approval
		var snap []byte
		if err := rows.Scan(&a.ID, &a.SubjectType, &a.SubjectID, &a.Decision, &a.Reviewer, &a.Note, &snap, &a.CreatedAt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(snap, &a.ClaimsSnapshot); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ---- Errors ----

// ValidationError lists what is wrong with a person's input.
type ValidationError struct {
	Problems []string
}

func (e *ValidationError) Error() string { return strings.Join(e.Problems, "; ") }

// uniqueErr turns a unique-constraint violation into a ValidationError.
func uniqueErr(err error, msg string) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23505" {
		return &ValidationError{Problems: []string{msg}}
	}
	return err
}

func prefixCols(prefix, cols string) string {
	parts := strings.Split(cols, ", ")
	for i, p := range parts {
		parts[i] = prefix + p
	}
	return strings.Join(parts, ", ")
}
