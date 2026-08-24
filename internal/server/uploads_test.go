package server_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/snapfix/snapfix/internal/config"
	"github.com/snapfix/snapfix/internal/engine"
	"github.com/snapfix/snapfix/internal/server"
	"github.com/snapfix/snapfix/internal/store"
)

// TestUploadFlow exercises create → chunks (with an out-of-order resume
// conflict) → status → complete. No external tools needed.
func TestUploadFlow(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := config.Config{InputDir: dir, OutputDir: dir, DataDir: dir}
	ts := httptest.NewServer(server.New(cfg, st, engine.New(st), nil, "test").Handler())
	defer ts.Close()

	payload := bytes.Repeat([]byte("snapfix!"), 1024) // 8 KiB
	half := len(payload) / 2

	// Create.
	body, _ := json.Marshal(map[string]any{"filename": "mydata.zip", "size": len(payload)})
	resp, err := http.Post(ts.URL+"/api/uploads", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var created struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&created)
	resp.Body.Close()
	if created.ID == "" {
		t.Fatal("no upload id")
	}

	put := func(offset int, data []byte) *http.Response {
		req, _ := http.NewRequest("PUT",
			fmt.Sprintf("%s/api/uploads/%s/chunks/%d", ts.URL, created.ID, offset),
			bytes.NewReader(data))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// First half.
	r1 := put(0, payload[:half])
	r1.Body.Close()
	if r1.StatusCode != 200 {
		t.Fatalf("chunk1 = %d", r1.StatusCode)
	}

	// Wrong offset (simulated lost response): expect 409 + good offset.
	r2 := put(0, payload[:half])
	var conflict struct {
		ReceivedBytes int64 `json:"receivedBytes"`
	}
	_ = json.NewDecoder(r2.Body).Decode(&conflict)
	r2.Body.Close()
	if r2.StatusCode != http.StatusConflict || conflict.ReceivedBytes != int64(half) {
		t.Fatalf("conflict = %d %+v", r2.StatusCode, conflict)
	}

	// Resume from the reported offset.
	r3 := put(int(conflict.ReceivedBytes), payload[half:])
	r3.Body.Close()
	if r3.StatusCode != 200 {
		t.Fatalf("chunk2 = %d", r3.StatusCode)
	}

	// Complete.
	resp, err = http.Post(fmt.Sprintf("%s/api/uploads/%s/complete", ts.URL, created.ID), "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	var done struct {
		Path string `json:"path"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&done)
	resp.Body.Close()
	if done.Path == "" {
		t.Fatal("no final path")
	}
	data, err := os.ReadFile(done.Path)
	if err != nil || !bytes.Equal(data, payload) {
		t.Fatalf("uploaded bytes mismatch (%v)", err)
	}
}
