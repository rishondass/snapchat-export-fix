package server

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"time"

	"github.com/snapfix/snapfix/internal/engine"
	"github.com/snapfix/snapfix/internal/ingest"
	"github.com/snapfix/snapfix/internal/match"
	"github.com/snapfix/snapfix/internal/pipeline"
	"github.com/snapfix/snapfix/internal/plan"
	"github.com/snapfix/snapfix/internal/report"
	"github.com/snapfix/snapfix/internal/store"
	"github.com/snapfix/snapfix/internal/tools"
)

type createJobRequest struct {
	Sources []string         `json:"sources"`
	Options pipeline.Options `json:"options"`
}

func (s *Server) handleCreateJob(w http.ResponseWriter, r *http.Request) {
	var req createJobRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	if len(req.Sources) == 0 {
		writeErr(w, http.StatusBadRequest, "no sources selected")
		return
	}
	for _, src := range req.Sources {
		abs, err := filepath.Abs(src)
		if err != nil || !s.inJail(abs) {
			writeErr(w, http.StatusForbidden, fmt.Sprintf("source %s is outside the allowed input directory", src))
			return
		}
	}
	if req.Options.OutDir == "" {
		req.Options.OutDir = filepath.Join(s.cfg.OutputDir, "job-"+time.Now().Format("20060102-150405"))
	}
	if req.Options.FallbackTZ == "" {
		req.Options.FallbackTZ = s.cfg.DefaultTZ
	}
	if req.Options.TempDir == "" {
		req.Options.TempDir = s.cfg.TempDir
	}

	id, summary, err := s.mgr.CreateJob(r.Context(), engine.JobConfig{
		Sources: req.Sources, Options: req.Options,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, map[string]any{"id": id, "plan": summary})
}

// jobView augments the stored job with live counts.
type jobView struct {
	*store.Job
	Counts        map[string]int `json:"counts"`
	WarningCounts map[string]int `json:"warningCounts"`
	Queued        bool           `json:"queued"`
}

func (s *Server) jobView(j *store.Job) jobView {
	v := jobView{
		Job:    j,
		Counts: map[string]int{},
		// Zero-filled so clients can sum keys without nil checks.
		WarningCounts: map[string]int{"info": 0, "warn": 0, "error": 0},
	}
	if counts, err := s.st.UnitCounts(j.ID); err == nil {
		v.Counts = counts
	}
	if wc, err := s.st.WarningCounts(j.ID); err == nil {
		names := map[int]string{0: "info", 1: "warn", 2: "error"}
		for sev, n := range wc {
			v.WarningCounts[names[sev]] = n
		}
	}
	return v
}

func (s *Server) handleListJobs(w http.ResponseWriter, r *http.Request) {
	jobs, err := s.st.ListJobs()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]jobView, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, s.jobView(j))
	}
	writeJSON(w, out)
}

func (s *Server) jobFromPath(w http.ResponseWriter, r *http.Request) (*store.Job, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad job id")
		return nil, false
	}
	job, err := s.st.GetJob(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "job not found")
		return nil, false
	}
	return job, true
}

func (s *Server) handleGetJob(w http.ResponseWriter, r *http.Request) {
	job, ok := s.jobFromPath(w, r)
	if !ok {
		return
	}
	writeJSON(w, s.jobView(job))
}

func (s *Server) jobAction(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		job, ok := s.jobFromPath(w, r)
		if !ok {
			return
		}
		var err error
		switch action {
		case "start":
			err = s.mgr.Start(job.ID)
		case "pause":
			err = s.mgr.Pause(job.ID)
		case "cancel":
			err = s.mgr.Cancel(job.ID)
		case "retry-failed":
			err = s.mgr.RetryFailed(job.ID)
		}
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, map[string]bool{"ok": true})
	}
}

type estimateRequest struct {
	VideoCompression string `json:"videoCompression"`
	ImageCompression string `json:"imageCompression"`
}

// handleEstimate measures projected output size for a job's sources at the
// requested compression levels. Runs real sample encodes — takes seconds.
func (s *Server) handleEstimate(w http.ResponseWriter, r *http.Request) {
	job, ok := s.jobFromPath(w, r)
	if !ok {
		return
	}
	var req estimateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	vl, err := plan.ParseLevel(req.VideoCompression)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	il, err := plan.ParseLevel(req.ImageCompression)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var cfg engine.JobConfig
	if err := json.Unmarshal(job.Config, &cfg); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}

	scan, err := ingest.Scan(r.Context(), cfg.Sources)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	defer scan.Close()
	var warns report.Collector
	mres := match.Match(scan.History.Entries, scan.Files, &warns)
	est, err := plan.RunEstimate(r.Context(), scan, mres, vl, il, tools.Detect(s.cfg.ToolsDir()), plan.EstimateOptions{})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, est)
}

func (s *Server) handleWarnings(w http.ResponseWriter, r *http.Request) {
	job, ok := s.jobFromPath(w, r)
	if !ok {
		return
	}
	f := store.WarningFilter{Code: r.URL.Query().Get("code")}
	if sv := r.URL.Query().Get("severity"); sv != "" {
		if n, err := strconv.Atoi(sv); err == nil {
			f.Severity = &n
		}
	}
	f.Limit, _ = strconv.Atoi(r.URL.Query().Get("limit"))
	f.Offset, _ = strconv.Atoi(r.URL.Query().Get("offset"))

	warnings, err := s.st.ListWarnings(job.ID, f)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	total, err := s.st.CountWarnings(job.ID, f)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if warnings == nil {
		warnings = []report.Warning{}
	}
	writeJSON(w, map[string]any{"warnings": warnings, "total": total})
}

func (s *Server) handleWarningsCSV(w http.ResponseWriter, r *http.Request) {
	job, ok := s.jobFromPath(w, r)
	if !ok {
		return
	}
	warnings, err := s.st.ListWarnings(job.ID, store.WarningFilter{Limit: 1_000_000})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="snapfix-job-%d-warnings.csv"`, job.ID))
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"severity", "code", "subject", "message"})
	for _, warn := range warnings {
		_ = cw.Write([]string{warn.Severity.String(), string(warn.Code), warn.Subject, warn.Message})
	}
	cw.Flush()
}

func (s *Server) handleUnits(w http.ResponseWriter, r *http.Request) {
	job, ok := s.jobFromPath(w, r)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	units, err := s.st.UnitsByState(job.ID, r.URL.Query().Get("state"), limit, offset)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if units == nil {
		units = []store.Unit{}
	}
	writeJSON(w, map[string]any{"units": units})
}
