package model

import (
	"encoding/json"
	"time"
)

const (
	RunSubmitted             = "submitted"
	RunPreparing             = "preparing"
	RunQueued                = "queued"
	RunRunning               = "running"
	RunCompleted             = "completed"
	RunCompletedWithFailures = "completed_with_failures"
	RunFailed                = "failed"
	RunCanceled              = "canceled"

	TaskPending   = "pending"
	TaskRunning   = "running"
	TaskSucceeded = "succeeded"
	TaskFailed    = "failed"
	TaskCanceled  = "canceled"

	AttemptRunning   = "running"
	AttemptSucceeded = "succeeded"
	AttemptFailed    = "failed"
	AttemptCanceled  = "canceled"

	AudioPending     = "pending"
	AudioNormalizing = "normalizing"
	AudioReady       = "ready"
	AudioFailed      = "failed"
)

type APIError struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

func (e APIError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return e.Code
}

type SubmitRunRequest struct {
	Priority    int            `json:"priority"`
	Repetitions int            `json:"repetitions"`
	Targets     []SubmitTarget `json:"targets"`
	Samples     []SubmitSample `json:"samples"`
}

type SubmitTarget struct {
	ID       string          `json:"id"`
	Provider string          `json:"provider"`
	Model    string          `json:"model"`
	APIKey   string          `json:"api_key"`
	Params   json.RawMessage `json:"params"`
	Pricing  json.RawMessage `json:"pricing"`
}

type SubmitSample struct {
	ID          string   `json:"id"`
	AudioPath   string   `json:"audio_path"`
	Language    string   `json:"language"`
	GroundTruth string   `json:"ground_truth"`
	Tags        []string `json:"tags"`
}

type Run struct {
	ID               int64      `json:"id"`
	Status           string     `json:"status"`
	Priority         int        `json:"priority"`
	Repetitions      int        `json:"repetitions"`
	RequestJSON      string     `json:"-"`
	ReportJSON       *string    `json:"-"`
	LastErrorCode    *string    `json:"last_error_code,omitempty"`
	LastErrorMessage *string    `json:"last_error_message,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
	PreparedAt       *time.Time `json:"prepared_at,omitempty"`
	StartedAt        *time.Time `json:"started_at,omitempty"`
	FinishedAt       *time.Time `json:"finished_at,omitempty"`
	CanceledAt       *time.Time `json:"canceled_at,omitempty"`
}

type Target struct {
	ID          int64
	RunID       int64
	TargetID    string
	Provider    string
	Model       string
	APIKey      string
	ParamsJSON  string
	PricingJSON *string
	CreatedAt   time.Time
}

type Sample struct {
	ID           int64
	RunID        int64
	SampleID     string
	AudioPath    string
	Language     string
	GroundTruth  string
	TagsJSON     *string
	AudioAssetID int64
	CreatedAt    time.Time
}

type AudioAsset struct {
	ID               int64
	OriginalPath     string
	FileSize         int64
	MtimeUnix        int64
	SHA256           *string
	DurationMS       *int64
	NormalizedPath   *string
	NormalizedFormat *string
	Status           string
	LockedBy         *string
	LockedUntil      *time.Time
	ErrorCode        *string
	ErrorMessage     *string
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

type Task struct {
	ID               int64      `json:"id"`
	RunID            int64      `json:"run_id"`
	SampleRowID      int64      `json:"-"`
	TargetRowID      int64      `json:"-"`
	SampleID         string     `json:"sample_id,omitempty"`
	TargetID         string     `json:"target_id,omitempty"`
	Provider         string     `json:"provider,omitempty"`
	Repetition       int        `json:"repetition"`
	Status           string     `json:"status"`
	Priority         int        `json:"priority"`
	AttemptCount     int        `json:"attempt_count"`
	MaxAttempts      int        `json:"max_attempts"`
	NextAttemptAfter *time.Time `json:"next_attempt_after,omitempty"`
	LockedBy         *string    `json:"locked_by,omitempty"`
	LockedUntil      *time.Time `json:"locked_until,omitempty"`
	CancelRequested  bool       `json:"cancel_requested"`
	LastErrorCode    *string    `json:"last_error_code,omitempty"`
	LastErrorMessage *string    `json:"last_error_message,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
	StartedAt        *time.Time `json:"started_at,omitempty"`
	FinishedAt       *time.Time `json:"finished_at,omitempty"`
}

type ClaimedTask struct {
	Task    Task
	Attempt Attempt
	Sample  Sample
	Target  Target
	Asset   AudioAsset
}

type Attempt struct {
	ID           int64
	TaskID       int64
	AttemptNo    int
	Status       string
	WorkerID     string
	StartedAt    time.Time
	FinishedAt   *time.Time
	ErrorCode    *string
	ErrorMessage *string
	Retryable    *bool
}

type TranscriptEvent struct {
	AttemptID         int64
	Seq               int
	Provider          string
	ProviderEventType string
	NormalizedType    string
	ElapsedMS         int64
	Text              string
	IsFinal           bool
	RawJSON           string
	CreatedAt         time.Time
}

type Result struct {
	TaskID       int64
	AttemptID    int64
	Transcript   string
	LatencyJSON  string
	CostJSON     *string
	ErrorCode    *string
	ErrorMessage *string
	CreatedAt    time.Time
}

type MetricValue struct {
	TaskID     int64
	Name       string
	Value      *float64
	MetricJSON *string
	CreatedAt  time.Time
}

type TaskCounts struct {
	Total     int `json:"total"`
	Pending   int `json:"pending"`
	Running   int `json:"running"`
	Succeeded int `json:"succeeded"`
	Failed    int `json:"failed"`
	Canceled  int `json:"canceled"`
}

func TerminalRunStatus(status string) bool {
	switch status {
	case RunCompleted, RunCompletedWithFailures, RunFailed, RunCanceled:
		return true
	default:
		return false
	}
}

func TerminalTaskStatus(status string) bool {
	switch status {
	case TaskSucceeded, TaskFailed, TaskCanceled:
		return true
	default:
		return false
	}
}
