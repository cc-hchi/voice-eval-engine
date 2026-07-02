package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand"
	"sync"
	"time"

	"golang.org/x/sync/semaphore"

	"voice-eval-engine/internal/audio"
	"voice-eval-engine/internal/config"
	"voice-eval-engine/internal/db"
	"voice-eval-engine/internal/model"
	"voice-eval-engine/internal/provider"
	"voice-eval-engine/internal/report"
	"voice-eval-engine/internal/scoring"
)

type Service struct {
	store       *db.Store
	registry    *ProviderRegistry
	audio       *audio.Service
	report      *report.Service
	cfg         config.Config
	workerID    string
	providerSem map[string]*semaphore.Weighted
}

func New(store *db.Store, registry *ProviderRegistry, audioSvc *audio.Service, reportSvc *report.Service, cfg config.Config) *Service {
	sems := map[string]*semaphore.Weighted{}
	for name, limit := range cfg.ProviderLimits {
		sems[name] = semaphore.NewWeighted(int64(limit))
	}
	return &Service{
		store:       store,
		registry:    registry,
		audio:       audioSvc,
		report:      reportSvc,
		cfg:         cfg,
		workerID:    fmt.Sprintf("worker-%d", time.Now().UnixNano()),
		providerSem: sems,
	}
}

func (s *Service) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for i := 0; i < s.cfg.Worker.Concurrency; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			s.loop(ctx, fmt.Sprintf("%s-%d", s.workerID, idx))
		}(i)
	}
	<-ctx.Done()
	wg.Wait()
}

func (s *Service) RunSweeper(ctx context.Context) {
	ticker := time.NewTicker(s.cfg.Sweeper.Duration())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.store.Sweep(ctx, s.cfg.Worker.LeaseDuration()); err != nil {
				slog.Error("sweep", "error", err)
			}
		}
	}
}

func (s *Service) loop(ctx context.Context, workerID string) {
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		claimed, err := s.store.ClaimTask(ctx, workerID, s.cfg.Worker.LeaseDuration())
		if err != nil {
			slog.Error("claim task", "worker", workerID, "error", err)
			time.Sleep(time.Second)
			continue
		}
		if claimed == nil {
			time.Sleep(500 * time.Millisecond)
			continue
		}
		s.execute(ctx, workerID, claimed)
	}
}

func (s *Service) execute(parent context.Context, workerID string, claimed *model.ClaimedTask) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()

	stopLease := make(chan struct{})
	go s.extendLease(ctx, stopLease, workerID, claimed.Task.ID)
	defer close(stopLease)

	errResult := func(code, message string, retryable bool) {
		backoff := retryBackoff(claimed.Task.AttemptCount)
		if err := s.store.CompleteTaskFailure(context.Background(), claimed.Task.ID, claimed.Attempt.ID, code, message, retryable, backoff); err != nil {
			slog.Error("complete task failure", "task_id", claimed.Task.ID, "error", err)
		}
	}

	params := map[string]any{}
	if err := json.Unmarshal([]byte(claimed.Target.ParamsJSON), &params); err != nil {
		errResult("provider_bad_request", err.Error(), false)
		return
	}
	p, err := s.registry.Get(claimed.Target.Provider)
	if err != nil {
		errResult("unsupported_provider", err.Error(), false)
		return
	}
	if err := p.ValidateParams(params); err != nil {
		errResult("unknown_param", err.Error(), false)
		return
	}

	normalized, err := s.audio.EnsureNormalized(ctx, claimed.Asset.ID, workerID, s.cfg.Worker.LeaseDuration())
	if err != nil {
		code, retryable := classifyAudioError(err)
		errResult(code, err.Error(), retryable)
		return
	}

	sem := s.providerSem[claimed.Target.Provider]
	if sem == nil {
		errResult("unsupported_provider", "missing provider semaphore", false)
		return
	}
	if err := sem.Acquire(ctx, 1); err != nil {
		errResult("internal_error", err.Error(), true)
		return
	}
	defer sem.Release(1)

	sink := &eventSink{
		store:     s.store,
		attemptID: claimed.Attempt.ID,
		provider:  claimed.Target.Provider,
	}
	result, err := p.TranscribeStream(ctx, provider.TranscribeRequest{
		TargetID:       claimed.Target.TargetID,
		Model:          claimed.Target.Model,
		APIKey:         claimed.Target.APIKey,
		Params:         params,
		AudioPCMPath:   normalized.Path,
		AudioDuration:  time.Duration(normalized.DurationMS) * time.Millisecond,
		SampleRate:     normalized.SampleRate,
		Channels:       normalized.Channels,
		SampleLanguage: claimed.Sample.Language,
		GroundTruth:    claimed.Sample.GroundTruth,
	}, sink)
	if err != nil {
		code, retryable := classifyProviderError(err)
		errResult(code, err.Error(), retryable)
		return
	}

	latencyJSON, _ := json.Marshal(result.Latency)
	costJSON := calculateCost(claimed.Target.PricingJSON, normalized.DurationMS)
	scores := scoring.Compute(claimed.Sample.GroundTruth, result.Transcript)
	metrics := []model.MetricValue{
		{Name: "MER", Value: &scores.MER},
		{Name: "WER", Value: &scores.WER},
		{Name: "CER", Value: &scores.CER},
	}
	res := model.Result{
		TaskID:      claimed.Task.ID,
		AttemptID:   claimed.Attempt.ID,
		Transcript:  result.Transcript,
		LatencyJSON: string(latencyJSON),
		CostJSON:    costJSON,
	}
	if err := s.store.CompleteTaskSuccess(context.Background(), claimed.Task.ID, claimed.Attempt.ID, res, metrics); err != nil {
		slog.Error("complete task success", "task_id", claimed.Task.ID, "error", err)
		return
	}
	_, _ = s.report.Build(context.Background(), claimed.Task.RunID)
}

func (s *Service) extendLease(ctx context.Context, stop <-chan struct{}, workerID string, taskID int64) {
	ticker := time.NewTicker(s.cfg.Worker.LeaseExtendInterval())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-stop:
			return
		case <-ticker.C:
			if err := s.store.ExtendTaskLease(ctx, taskID, workerID, s.cfg.Worker.LeaseDuration()); err != nil {
				slog.Error("extend task lease", "task_id", taskID, "error", err)
			}
		}
	}
}

type eventSink struct {
	store     *db.Store
	attemptID int64
	provider  string
	mu        sync.Mutex
	seq       int
}

func (s *eventSink) Emit(ctx context.Context, event provider.TranscriptEvent) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	raw := ""
	if len(event.RawJSON) > 0 {
		raw = string(event.RawJSON)
	}
	return s.store.InsertTranscriptEvent(ctx, model.TranscriptEvent{
		AttemptID:         s.attemptID,
		Seq:               s.seq,
		Provider:          s.provider,
		ProviderEventType: event.ProviderEventType,
		NormalizedType:    event.NormalizedType,
		ElapsedMS:         event.ElapsedMS,
		Text:              event.Text,
		IsFinal:           event.IsFinal,
		RawJSON:           raw,
	})
}

func classifyAudioError(err error) (string, bool) {
	var audioErr audio.Error
	if errors.As(err, &audioErr) {
		return audioErr.Code, audioErr.Retryable
	}
	return "audio_normalize_error", false
}

func classifyProviderError(err error) (string, bool) {
	var providerErr provider.ProviderError
	if errors.As(err, &providerErr) {
		return providerErr.Code, providerErr.Retryable
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "network_error", true
	}
	return "network_error", true
}

func retryBackoff(attempt int) time.Duration {
	var base time.Duration
	switch attempt {
	case 0, 1:
		base = 5 * time.Second
	case 2:
		base = 30 * time.Second
	default:
		base = 2 * time.Minute
	}
	jitter := 0.8 + rand.Float64()*0.4
	return time.Duration(float64(base) * jitter)
}

func calculateCost(pricingJSON *string, durationMS int64) *string {
	if pricingJSON == nil || *pricingJSON == "" {
		return nil
	}
	var pricing struct {
		Unit       string  `json:"unit"`
		USDPerUnit float64 `json:"usd_per_unit"`
	}
	if err := json.Unmarshal([]byte(*pricingJSON), &pricing); err != nil {
		return nil
	}
	if pricing.Unit != "audio_minute" || pricing.USDPerUnit == 0 {
		return nil
	}
	usd := (float64(durationMS) / 60000.0) * pricing.USDPerUnit
	data, _ := json.Marshal(map[string]any{"unit": pricing.Unit, "usd": usd, "usd_per_unit": pricing.USDPerUnit})
	out := string(data)
	return &out
}
