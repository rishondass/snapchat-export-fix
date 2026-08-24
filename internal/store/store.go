// Package store persists jobs, work-unit states, and warnings in SQLite
// (pure-Go driver, no CGO) so runs survive crashes and restarts.
package store

import (
	"database/sql"
	"embed"
	"encoding/json"
	"fmt"
	"time"

	_ "modernc.org/sqlite"

	"github.com/snapfix/snapfix/internal/report"
)

//go:embed schema.sql
var schemaFS embed.FS

// Job states.
const (
	JobCreated   = "created"
	JobPlanning  = "planning"
	JobReady     = "ready"
	JobRunning   = "running"
	JobPaused    = "paused"
	JobCancelled = "cancelled"
	JobDone      = "done"
	JobFailed    = "failed"
)

// Unit states.
const (
	UnitPending = "pending"
	UnitRunning = "running"
	UnitDone    = "done"
	UnitFailed  = "failed"
	UnitSkipped = "skipped"
)

// Store wraps the SQLite database. The modernc driver is happiest with a
// single writer, so writes go through one connection.
type Store struct {
	db *sql.DB
}

// Open creates/migrates the database at path.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	schema, err := schemaFS.ReadFile("schema.sql")
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(string(schema)); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Job is a stored job row.
type Job struct {
	ID        int64           `json:"id"`
	CreatedAt time.Time       `json:"createdAt"`
	State     string          `json:"state"`
	Config    json.RawMessage `json:"config"`
	Plan      json.RawMessage `json:"plan,omitempty"`
	Error     string          `json:"error,omitempty"`
}

// CreateJob inserts a new job in state created.
func (s *Store) CreateJob(config any) (int64, error) {
	cfg, err := json.Marshal(config)
	if err != nil {
		return 0, err
	}
	res, err := s.db.Exec(`INSERT INTO jobs (created_at, state, config_json) VALUES (?, ?, ?)`,
		time.Now().Unix(), JobCreated, string(cfg))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// SetJobState transitions a job; error text is stored for failed states.
func (s *Store) SetJobState(id int64, state, errText string) error {
	_, err := s.db.Exec(`UPDATE jobs SET state = ?, error = ? WHERE id = ?`, state, errText, id)
	return err
}

// SetJobPlan stores the scan-report summary shown by the UI.
func (s *Store) SetJobPlan(id int64, plan any) error {
	data, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`UPDATE jobs SET plan_json = ? WHERE id = ?`, string(data), id)
	return err
}

// GetJob fetches one job.
func (s *Store) GetJob(id int64) (*Job, error) {
	row := s.db.QueryRow(`SELECT id, created_at, state, config_json, COALESCE(plan_json,''), COALESCE(error,'') FROM jobs WHERE id = ?`, id)
	return scanJob(row)
}

// ListJobs returns all jobs newest-first.
func (s *Store) ListJobs() ([]*Job, error) {
	rows, err := s.db.Query(`SELECT id, created_at, state, config_json, COALESCE(plan_json,''), COALESCE(error,'') FROM jobs ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// JobsInState lists job ids currently in the given state.
func (s *Store) JobsInState(state string) ([]int64, error) {
	rows, err := s.db.Query(`SELECT id FROM jobs WHERE state = ? ORDER BY id`, state)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

type rowScanner interface{ Scan(dest ...any) error }

func scanJob(r rowScanner) (*Job, error) {
	var j Job
	var created int64
	var cfg, plan, errText string
	if err := r.Scan(&j.ID, &created, &j.State, &cfg, &plan, &errText); err != nil {
		return nil, err
	}
	j.CreatedAt = time.Unix(created, 0).UTC()
	j.Config = json.RawMessage(cfg)
	if plan != "" {
		j.Plan = json.RawMessage(plan)
	}
	j.Error = errText
	return &j, nil
}

// SetSources replaces a job's source fingerprints.
func (s *Store) SetSources(jobID int64, paths, fingerprints []string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM job_sources WHERE job_id = ?`, jobID); err != nil {
		return err
	}
	for i := range paths {
		if _, err := tx.Exec(`INSERT INTO job_sources (job_id, path, fingerprint) VALUES (?, ?, ?)`,
			jobID, paths[i], fingerprints[i]); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Sources returns a job's stored source paths and fingerprints.
func (s *Store) Sources(jobID int64) (paths, fingerprints []string, err error) {
	rows, err := s.db.Query(`SELECT path, fingerprint FROM job_sources WHERE job_id = ? ORDER BY path`, jobID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p, f string
		if err := rows.Scan(&p, &f); err != nil {
			return nil, nil, err
		}
		paths = append(paths, p)
		fingerprints = append(fingerprints, f)
	}
	return paths, fingerprints, rows.Err()
}

// Unit is a stored work unit.
type Unit struct {
	ID       int64    `json:"id"`
	JobID    int64    `json:"jobId"`
	Key      string   `json:"key"`
	Kind     string   `json:"kind"`
	Subject  string   `json:"subject"`
	State    string   `json:"state"`
	Attempts int      `json:"attempts"`
	Error    string   `json:"error,omitempty"`
	Outputs  []string `json:"outputs,omitempty"`
}

// SyncUnits inserts units that don't exist yet (matching by unit_key) and
// returns the stored state of every given key. Existing rows keep their
// state — that is what makes resume skip finished work.
func (s *Store) SyncUnits(jobID int64, units []Unit) (map[string]Unit, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	for _, u := range units {
		if _, err := tx.Exec(
			`INSERT INTO work_units (job_id, unit_key, kind, subject, state, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?)
			 ON CONFLICT(job_id, unit_key) DO NOTHING`,
			jobID, u.Key, u.Kind, u.Subject, UnitPending, now); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	rows, err := s.db.Query(
		`SELECT id, unit_key, kind, subject, state, attempts, COALESCE(error,''), COALESCE(outputs_json,'') FROM work_units WHERE job_id = ?`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]Unit)
	for rows.Next() {
		u, err := scanUnit(rows, jobID)
		if err != nil {
			return nil, err
		}
		out[u.Key] = u
	}
	return out, rows.Err()
}

func scanUnit(r rowScanner, jobID int64) (Unit, error) {
	var u Unit
	var errText, outputs string
	if err := r.Scan(&u.ID, &u.Key, &u.Kind, &u.Subject, &u.State, &u.Attempts, &errText, &outputs); err != nil {
		return u, err
	}
	u.JobID = jobID
	u.Error = errText
	if outputs != "" {
		_ = json.Unmarshal([]byte(outputs), &u.Outputs)
	}
	return u, nil
}

// MarkUnit transitions a unit's state.
func (s *Store) MarkUnit(id int64, state, errText string, outputs []string) error {
	var outJSON string
	if len(outputs) > 0 {
		b, err := json.Marshal(outputs)
		if err != nil {
			return err
		}
		outJSON = string(b)
	}
	attempts := 0
	if state == UnitRunning {
		attempts = 1
	}
	_, err := s.db.Exec(
		`UPDATE work_units SET state = ?, error = ?, outputs_json = CASE WHEN ? != '' THEN ? ELSE outputs_json END,
		 attempts = attempts + ?, updated_at = ? WHERE id = ?`,
		state, errText, outJSON, outJSON, attempts, time.Now().Unix(), id)
	return err
}

// ResetRunning returns crashed/paused units to pending.
func (s *Store) ResetRunning(jobID int64) error {
	_, err := s.db.Exec(`UPDATE work_units SET state = ?, updated_at = ? WHERE job_id = ? AND state = ?`,
		UnitPending, time.Now().Unix(), jobID, UnitRunning)
	return err
}

// RetryFailed returns failed units to pending.
func (s *Store) RetryFailed(jobID int64) (int64, error) {
	res, err := s.db.Exec(`UPDATE work_units SET state = ?, error = NULL, updated_at = ? WHERE job_id = ? AND state = ?`,
		UnitPending, time.Now().Unix(), jobID, UnitFailed)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// UnitCounts returns per-state unit totals for a job. Every state key is
// present (zero-filled) so API consumers can sum without nil checks.
func (s *Store) UnitCounts(jobID int64) (map[string]int, error) {
	rows, err := s.db.Query(`SELECT state, COUNT(*) FROM work_units WHERE job_id = ? GROUP BY state`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{
		UnitPending: 0, UnitRunning: 0, UnitDone: 0, UnitFailed: 0, UnitSkipped: 0,
	}
	for rows.Next() {
		var state string
		var n int
		if err := rows.Scan(&state, &n); err != nil {
			return nil, err
		}
		out[state] = n
	}
	return out, rows.Err()
}

// UnitsByState lists a job's units filtered by state ("" = all).
func (s *Store) UnitsByState(jobID int64, state string, limit, offset int) ([]Unit, error) {
	if limit <= 0 {
		limit = 200
	}
	q := `SELECT id, unit_key, kind, subject, state, attempts, COALESCE(error,''), COALESCE(outputs_json,'')
	      FROM work_units WHERE job_id = ?`
	args := []any{jobID}
	if state != "" {
		q += ` AND state = ?`
		args = append(args, state)
	}
	q += ` ORDER BY id LIMIT ? OFFSET ?`
	args = append(args, limit, offset)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Unit
	for rows.Next() {
		u, err := scanUnit(rows, jobID)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// DoneOutputs returns the output paths of all finished units (used to seed
// the organizer's collision set on resume).
func (s *Store) DoneOutputs(jobID int64) ([]string, error) {
	rows, err := s.db.Query(`SELECT COALESCE(outputs_json,'') FROM work_units WHERE job_id = ? AND state = ?`,
		jobID, UnitDone)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		if s == "" {
			continue
		}
		var paths []string
		if json.Unmarshal([]byte(s), &paths) == nil {
			out = append(out, paths...)
		}
	}
	return out, rows.Err()
}

// AddWarning persists one warning.
func (s *Store) AddWarning(jobID, unitID int64, w report.Warning) error {
	_, err := s.db.Exec(
		`INSERT INTO warnings (job_id, unit_id, code, severity, subject, message, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		jobID, nullable(unitID), string(w.Code), int(w.Severity), w.Subject, w.Message, time.Now().Unix())
	return err
}

func nullable(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

// WarningFilter narrows ListWarnings.
type WarningFilter struct {
	Code     string
	Severity *int
	Limit    int
	Offset   int
}

// ListWarnings returns warnings for a job, newest-first.
func (s *Store) ListWarnings(jobID int64, f WarningFilter) ([]report.Warning, error) {
	if f.Limit <= 0 {
		f.Limit = 500
	}
	q := `SELECT code, severity, COALESCE(subject,''), message, COALESCE(unit_id,0) FROM warnings WHERE job_id = ?`
	args := []any{jobID}
	if f.Code != "" {
		q += ` AND code = ?`
		args = append(args, f.Code)
	}
	if f.Severity != nil {
		q += ` AND severity = ?`
		args = append(args, *f.Severity)
	}
	q += ` ORDER BY id DESC LIMIT ? OFFSET ?`
	args = append(args, f.Limit, f.Offset)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []report.Warning
	for rows.Next() {
		var w report.Warning
		var sev int
		var code string
		if err := rows.Scan(&code, &sev, &w.Subject, &w.Message, &w.UnitID); err != nil {
			return nil, err
		}
		w.Code = report.Code(code)
		w.Severity = report.Severity(sev)
		out = append(out, w)
	}
	return out, rows.Err()
}

// CountWarnings returns the total matching a filter (for pagination).
func (s *Store) CountWarnings(jobID int64, f WarningFilter) (int, error) {
	q := `SELECT COUNT(*) FROM warnings WHERE job_id = ?`
	args := []any{jobID}
	if f.Code != "" {
		q += ` AND code = ?`
		args = append(args, f.Code)
	}
	if f.Severity != nil {
		q += ` AND severity = ?`
		args = append(args, *f.Severity)
	}
	var n int
	err := s.db.QueryRow(q, args...).Scan(&n)
	return n, err
}

// WarningCounts returns totals by severity for a job.
func (s *Store) WarningCounts(jobID int64) (map[int]int, error) {
	rows, err := s.db.Query(`SELECT severity, COUNT(*) FROM warnings WHERE job_id = ? GROUP BY severity`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int]int)
	for rows.Next() {
		var sev, n int
		if err := rows.Scan(&sev, &n); err != nil {
			return nil, err
		}
		out[sev] = n
	}
	return out, rows.Err()
}

// Setting reads a settings value ("" when absent).
func (s *Store) Setting(key string) (string, error) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return v, err
}

// SetSetting upserts a settings value.
func (s *Store) SetSetting(key, value string) error {
	_, err := s.db.Exec(`INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}
