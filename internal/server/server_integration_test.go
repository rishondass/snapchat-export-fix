//go:build integration

package server_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/snapfix/snapfix/internal/config"
	"github.com/snapfix/snapfix/internal/engine"
	"github.com/snapfix/snapfix/internal/export"
	"github.com/snapfix/snapfix/internal/fixture"
	"github.com/snapfix/snapfix/internal/server"
	"github.com/snapfix/snapfix/internal/store"
	"github.com/snapfix/snapfix/internal/tools"
)

func TestAPISurface(t *testing.T) {
	if p := tools.Detect(""); p.ExifTool == "" {
		t.Skip("exiftool not installed")
	}

	dir := t.TempDir()
	exportDir := filepath.Join(dir, "input")
	base := time.Date(2024, 5, 5, 12, 0, 0, 0, time.UTC)
	spec := fixture.Spec{Items: []fixture.Item{
		{Time: base, Type: export.MediaImage, Lat: 40.7, Lon: -74.0, HasGPS: true},
		{Time: base.Add(time.Hour), Type: export.MediaImage, Overlay: true},
	}}
	zips, err := fixture.GenerateZips(exportDir, spec)
	if err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(filepath.Join(dir, "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Config{
		Bind: ":0", DataDir: dir, InputDir: exportDir,
		OutputDir: filepath.Join(dir, "out"), DefaultTZ: "UTC",
	}
	mgr := engine.New(st)
	ts := httptest.NewServer(server.New(cfg, st, mgr, nil, "test").Handler())
	defer ts.Close()

	get := func(path string, into any) *http.Response {
		t.Helper()
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		if into != nil {
			defer resp.Body.Close()
			if err := json.NewDecoder(resp.Body).Decode(into); err != nil {
				t.Fatalf("GET %s: %v", path, err)
			}
		}
		return resp
	}
	post := func(path string, body any, into any) *http.Response {
		t.Helper()
		var buf bytes.Buffer
		if body != nil {
			_ = json.NewEncoder(&buf).Encode(body)
		}
		resp, err := http.Post(ts.URL+path, "application/json", &buf)
		if err != nil {
			t.Fatal(err)
		}
		if into != nil {
			defer resp.Body.Close()
			if err := json.NewDecoder(resp.Body).Decode(into); err != nil {
				t.Fatalf("POST %s: %v", path, err)
			}
		}
		return resp
	}

	// System + config + browse.
	var sys map[string]any
	get("/api/system", &sys)
	if sys["os"] == "" {
		t.Error("system: missing os")
	}
	var browse struct {
		Entries []map[string]any `json:"entries"`
	}
	get("/api/sources/browse", &browse)
	foundZip := false
	for _, e := range browse.Entries {
		if strings.HasSuffix(e["name"].(string), ".zip") && e["looksLikeExport"] == true {
			foundZip = true
		}
	}
	if !foundZip {
		t.Errorf("browse did not flag export zips: %v", browse.Entries)
	}

	// Jail enforcement.
	resp := get("/api/sources/browse?path="+dir, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("browse outside jail = %d, want 403", resp.StatusCode)
	}

	// Create job.
	var created struct {
		ID   int64              `json:"id"`
		Plan engine.PlanSummary `json:"plan"`
	}
	post("/api/jobs", map[string]any{
		"sources": zips,
		"options": map[string]any{
			"overlayMode": "burnin_keep_clean", "mergeSegments": true, "hwaccel": "none",
		},
	}, &created)
	if created.Plan.Memories != 2 {
		t.Fatalf("plan = %+v", created.Plan)
	}

	// Job list + detail with counts.
	var jobs []map[string]any
	get("/api/jobs", &jobs)
	if len(jobs) != 1 {
		t.Fatalf("jobs = %d", len(jobs))
	}
	var job map[string]any
	get(fmt.Sprintf("/api/jobs/%d", created.ID), &job)
	if job["state"] != "ready" {
		t.Fatalf("job state = %v", job["state"])
	}

	// Start and wait for done.
	var okResp map[string]bool
	post(fmt.Sprintf("/api/jobs/%d/start", created.ID), nil, &okResp)
	deadline := time.Now().Add(60 * time.Second)
	for {
		get(fmt.Sprintf("/api/jobs/%d", created.ID), &job)
		if job["state"] == "done" {
			break
		}
		if job["state"] == "failed" || time.Now().After(deadline) {
			t.Fatalf("job state = %v (%v)", job["state"], job["error"])
		}
		time.Sleep(100 * time.Millisecond)
	}
	counts := job["counts"].(map[string]any)
	if counts["done"].(float64) != 2 {
		t.Fatalf("counts = %v", counts)
	}

	// Warnings endpoint (GPS_MISSING should exist for the overlay item).
	var warnings struct {
		Warnings []map[string]any `json:"warnings"`
		Total    int              `json:"total"`
	}
	get(fmt.Sprintf("/api/jobs/%d/warnings", created.ID), &warnings)
	if warnings.Total == 0 {
		t.Error("expected planning warnings")
	}

	// Output tree: burn_keep_clean on 1 overlay item → 3 files.
	var tree struct {
		Entries []map[string]any `json:"entries"`
	}
	get(fmt.Sprintf("/api/jobs/%d/output/tree", created.ID), &tree)
	if len(tree.Entries) != 3 {
		t.Fatalf("output tree = %v, want 3 files", tree.Entries)
	}

	// File download + zip download.
	first := tree.Entries[0]["path"].(string)
	resp = get(fmt.Sprintf("/api/output/file?job=%d&path=%s", created.ID, first), nil)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("file download = %d", resp.StatusCode)
	}
	resp = get(fmt.Sprintf("/api/jobs/%d/output.zip", created.ID), nil)
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/zip" {
		t.Errorf("zip download = %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	resp.Body.Close()

	// Units endpoint.
	var units struct {
		Units []map[string]any `json:"units"`
	}
	get(fmt.Sprintf("/api/jobs/%d/units?state=done", created.ID), &units)
	if len(units.Units) != 2 {
		t.Errorf("done units = %d, want 2", len(units.Units))
	}

	// Estimate endpoint (lossless = instant path).
	var est map[string]any
	post(fmt.Sprintf("/api/jobs/%d/estimate", created.ID),
		map[string]string{"videoCompression": "lossless", "imageCompression": "low"}, &est)
	if est["imageRatio"] == nil {
		t.Errorf("estimate = %v", est)
	}
}

func TestAPIAuth(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Config{InputDir: dir, OutputDir: dir, DataDir: dir, AuthToken: "secret"}
	ts := httptest.NewServer(server.New(cfg, st, engine.New(st), nil, "test").Handler())
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/api/jobs")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated = %d, want 401", resp.StatusCode)
	}

	req, _ := http.NewRequest("GET", ts.URL+"/api/jobs", nil)
	req.Header.Set("Authorization", "Bearer secret")
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("authenticated = %d, want 200", resp2.StatusCode)
	}
}
