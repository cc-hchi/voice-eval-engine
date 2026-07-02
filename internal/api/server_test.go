package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"voice-eval-engine/internal/db"
	"voice-eval-engine/internal/model"
	"voice-eval-engine/internal/report"
)

func TestValidateSubmit(t *testing.T) {
	dir := t.TempDir()
	audioPath := filepath.Join(dir, "a.wav")
	if err := os.WriteFile(audioPath, []byte("not-real-audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	req := model.SubmitRunRequest{
		Repetitions: 1,
		Targets: []model.SubmitTarget{{
			ID: "openai-commit-500", Provider: "openai", Model: "gpt-realtime-whisper", APIKey: "key",
		}},
		Samples: []model.SubmitSample{{
			ID: "sample-001", AudioPath: audioPath, GroundTruth: "hello",
		}},
	}
	if err := validateSubmit(req); err != nil {
		t.Fatalf("validateSubmit returned error: %v", err)
	}
	req.Targets[0].Provider = "other"
	if err := validateSubmit(req); err == nil {
		t.Fatalf("expected provider validation error")
	}
}

func TestListRuns(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(filepath.Join(t.TempDir(), "eval.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	runID, err := store.InsertRun(ctx, `{}`, 0, 1)
	if err != nil {
		t.Fatal(err)
	}

	server := NewServer(store, report.NewService(store))
	req := httptest.NewRequest(http.MethodGet, "/api/v1/runs", nil)
	rr := httptest.NewRecorder()
	server.Routes().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status got %d body %s", rr.Code, rr.Body.String())
	}
	var body struct {
		Data struct {
			Runs []struct {
				Run model.Run `json:"run"`
			} `json:"runs"`
		} `json:"data"`
	}
	if err := json.NewDecoder(rr.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if len(body.Data.Runs) != 1 || body.Data.Runs[0].Run.ID != runID {
		t.Fatalf("runs got %#v, want run %d", body.Data.Runs, runID)
	}
}
