package db

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"voice-eval-engine/internal/model"
)

func TestPrepareClaimAndFailTask(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "eval.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	audioPath := filepath.Join(t.TempDir(), "a.wav")
	if err := os.WriteFile(audioPath, []byte("fake"), 0o644); err != nil {
		t.Fatal(err)
	}
	req := model.SubmitRunRequest{
		Priority:    2,
		Repetitions: 1,
		Targets: []model.SubmitTarget{{
			ID: "t1", Provider: "openai", Model: "gpt-realtime-whisper", APIKey: "key", Params: json.RawMessage(`{}`),
		}},
		Samples: []model.SubmitSample{{
			ID: "s1", AudioPath: audioPath, GroundTruth: "hello",
		}},
	}
	data, _ := json.Marshal(req)
	runID, err := store.InsertRun(ctx, string(data), req.Priority, req.Repetitions)
	if err != nil {
		t.Fatal(err)
	}
	run, err := store.GetRun(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.PrepareRun(ctx, run, req, 1); err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimTask(ctx, "w1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if claimed == nil {
		t.Fatalf("expected claimed task")
	}
	if claimed.Task.AttemptCount != 1 || claimed.Attempt.AttemptNo != 1 {
		t.Fatalf("bad attempt counts: task=%d attempt=%d", claimed.Task.AttemptCount, claimed.Attempt.AttemptNo)
	}
	if err := store.CompleteTaskFailure(ctx, claimed.Task.ID, claimed.Attempt.ID, "unknown_param", "bad", false, 0); err != nil {
		t.Fatal(err)
	}
	counts, err := store.RunCounts(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if counts.Failed != 1 {
		t.Fatalf("failed count got %d want 1", counts.Failed)
	}
	runs, err := store.ListRuns(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].ID != runID {
		t.Fatalf("ListRuns got %#v, want run %d", runs, runID)
	}
	stats, err := store.RunStats(ctx, runID)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Samples != 1 || stats.Targets != 1 {
		t.Fatalf("RunStats got samples=%d targets=%d, want 1/1", stats.Samples, stats.Targets)
	}
}
