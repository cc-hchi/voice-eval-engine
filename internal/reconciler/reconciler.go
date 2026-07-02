package reconciler

import (
	"context"
	"encoding/json"
	"log/slog"

	"voice-eval-engine/internal/config"
	"voice-eval-engine/internal/db"
	"voice-eval-engine/internal/model"
)

type Service struct {
	store *db.Store
	cfg   config.Config
}

func New(store *db.Store, cfg config.Config) *Service {
	return &Service{store: store, cfg: cfg}
}

func (s *Service) Run(ctx context.Context) {
	ticker := timeTicker(ctx, s.cfg.Reconciler.Duration())
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker:
			s.tick(ctx)
		}
	}
}

func (s *Service) tick(ctx context.Context) {
	runs, err := s.store.ListRunsForReconcile(ctx, 10)
	if err != nil {
		slog.Error("list runs for reconcile", "error", err)
		return
	}
	for _, run := range runs {
		var req model.SubmitRunRequest
		if err := json.Unmarshal([]byte(run.RequestJSON), &req); err != nil {
			_ = s.store.MarkRunFailed(ctx, run.ID, "prepare_failed", err.Error())
			continue
		}
		if req.Repetitions == 0 {
			req.Repetitions = 1
		}
		if err := s.store.PrepareRun(ctx, run, req, s.cfg.Worker.MaxAttempts); err != nil {
			slog.Error("prepare run", "run_id", run.ID, "error", err)
			_ = s.store.MarkRunFailed(ctx, run.ID, "prepare_failed", err.Error())
		}
	}
}
