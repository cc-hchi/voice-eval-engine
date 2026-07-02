package report

import (
	"context"
	"encoding/json"
	"math"
	"sort"

	"voice-eval-engine/internal/db"
)

type Service struct {
	store *db.Store
}

func NewService(store *db.Store) *Service {
	return &Service{store: store}
}

type Report struct {
	RunID       int64              `json:"run_id"`
	RunStatus   string             `json:"run_status"`
	TaskCounts  any                `json:"task_counts"`
	Leaderboard []TargetAggregate  `json:"leaderboard"`
	Results     []TaskResultDetail `json:"results"`
}

type TargetAggregate struct {
	TargetID    string   `json:"target_id"`
	Provider    string   `json:"provider"`
	Tasks       int      `json:"tasks"`
	MeanMER     *float64 `json:"mean_mer,omitempty"`
	MeanWER     *float64 `json:"mean_wer,omitempty"`
	MeanCER     *float64 `json:"mean_cer,omitempty"`
	P50TTFTMS   *float64 `json:"p50_ttft_ms,omitempty"`
	MeanCostUSD *float64 `json:"mean_cost_usd,omitempty"`
	Overall     *float64 `json:"overall_score,omitempty"`
	Unreliable  bool     `json:"unreliable"`
}

type TaskResultDetail struct {
	TaskID      int64          `json:"task_id"`
	SampleID    string         `json:"sample_id"`
	TargetID    string         `json:"target_id"`
	Provider    string         `json:"provider"`
	Repetition  int            `json:"repetition"`
	AudioPath   string         `json:"audio_path"`
	Language    *string        `json:"language,omitempty"`
	Tags        []string       `json:"tags,omitempty"`
	DurationMS  *int64         `json:"duration_ms,omitempty"`
	Transcript  string         `json:"transcript"`
	GroundTruth string         `json:"ground_truth"`
	MER         *float64       `json:"mer,omitempty"`
	WER         *float64       `json:"wer,omitempty"`
	CER         *float64       `json:"cer,omitempty"`
	Latency     map[string]any `json:"latency,omitempty"`
	Cost        map[string]any `json:"cost,omitempty"`
}

func (s *Service) Build(ctx context.Context, runID int64) (Report, error) {
	run, err := s.store.GetRun(ctx, runID)
	if err != nil {
		return Report{}, err
	}
	counts, err := s.store.RunCounts(ctx, runID)
	if err != nil {
		return Report{}, err
	}
	rows, err := s.store.ListSucceededTaskResults(ctx, runID)
	if err != nil {
		return Report{}, err
	}
	report := Report{RunID: runID, RunStatus: run.Status, TaskCounts: counts}
	grouped := map[string][]TaskResultDetail{}
	for _, row := range rows {
		var tags []string
		if row.TagsJSON != nil {
			_ = json.Unmarshal([]byte(*row.TagsJSON), &tags)
		}
		detail := TaskResultDetail{
			TaskID: row.TaskID, SampleID: row.SampleID, TargetID: row.TargetID, Provider: row.Provider,
			Repetition: row.Repetition, AudioPath: row.AudioPath, Language: row.Language, Tags: tags,
			DurationMS: row.DurationMS, Transcript: row.Transcript, GroundTruth: row.GroundTruth,
			MER: row.MER, WER: row.WER, CER: row.CER,
		}
		_ = json.Unmarshal([]byte(row.LatencyJSON), &detail.Latency)
		if row.CostJSON.Valid {
			_ = json.Unmarshal([]byte(row.CostJSON.String), &detail.Cost)
		}
		report.Results = append(report.Results, detail)
		grouped[row.TargetID] = append(grouped[row.TargetID], detail)
	}
	for targetID, details := range grouped {
		agg := TargetAggregate{TargetID: targetID, Provider: details[0].Provider, Tasks: len(details)}
		agg.MeanMER = mean(metricValues(details, func(d TaskResultDetail) *float64 { return d.MER }))
		agg.MeanWER = mean(metricValues(details, func(d TaskResultDetail) *float64 { return d.WER }))
		agg.MeanCER = mean(metricValues(details, func(d TaskResultDetail) *float64 { return d.CER }))
		agg.P50TTFTMS = percentile(latencyValues(details, "ttft_ms"), 50)
		agg.MeanCostUSD = mean(costValues(details))
		if agg.MeanMER != nil {
			score := 1 - *agg.MeanMER
			if agg.P50TTFTMS != nil {
				score -= math.Min(*agg.P50TTFTMS/100000, 0.3)
			}
			agg.Overall = &score
		}
		report.Leaderboard = append(report.Leaderboard, agg)
	}
	sort.Slice(report.Leaderboard, func(i, j int) bool {
		a, b := report.Leaderboard[i], report.Leaderboard[j]
		if a.Overall != nil && b.Overall != nil && *a.Overall != *b.Overall {
			return *a.Overall > *b.Overall
		}
		if a.MeanMER != nil && b.MeanMER != nil && *a.MeanMER != *b.MeanMER {
			return *a.MeanMER < *b.MeanMER
		}
		return a.TargetID < b.TargetID
	})
	if data, err := json.Marshal(report); err == nil {
		_ = s.store.UpdateRunReport(ctx, runID, string(data))
	}
	return report, nil
}

func metricValues(details []TaskResultDetail, f func(TaskResultDetail) *float64) []float64 {
	var out []float64
	for _, detail := range details {
		if v := f(detail); v != nil {
			out = append(out, *v)
		}
	}
	return out
}

func latencyValues(details []TaskResultDetail, key string) []float64 {
	var out []float64
	for _, detail := range details {
		if detail.Latency == nil {
			continue
		}
		if v, ok := detail.Latency[key].(float64); ok {
			out = append(out, v)
		}
	}
	return out
}

func costValues(details []TaskResultDetail) []float64 {
	var out []float64
	for _, detail := range details {
		if detail.Cost == nil {
			continue
		}
		if v, ok := detail.Cost["usd"].(float64); ok {
			out = append(out, v)
		}
	}
	return out
}

func mean(values []float64) *float64 {
	if len(values) == 0 {
		return nil
	}
	var sum float64
	for _, v := range values {
		sum += v
	}
	out := sum / float64(len(values))
	return &out
}

func percentile(values []float64, p float64) *float64 {
	if len(values) == 0 {
		return nil
	}
	sort.Float64s(values)
	idx := int(math.Round((p / 100) * float64(len(values)-1)))
	out := values[idx]
	return &out
}
