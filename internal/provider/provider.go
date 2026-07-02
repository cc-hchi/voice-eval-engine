package provider

import (
	"context"
	"encoding/json"
	"time"
)

type Provider interface {
	Name() string
	ValidateParams(params map[string]any) error
	TranscribeStream(ctx context.Context, req TranscribeRequest, sink EventSink) (TranscribeResult, error)
}

type EventSink interface {
	Emit(ctx context.Context, event TranscriptEvent) error
}

type TranscribeRequest struct {
	TargetID       string
	Model          string
	APIKey         string
	Params         map[string]any
	AudioPCMPath   string
	AudioDuration  time.Duration
	SampleRate     int
	Channels       int
	SampleLanguage string
	GroundTruth    string
}

type TranscriptEvent struct {
	ProviderEventType string
	NormalizedType    string
	ElapsedMS         int64
	Text              string
	IsFinal           bool
	RawJSON           json.RawMessage
}

type TranscribeResult struct {
	Transcript       string
	Latency          LatencyMetrics
	ProviderMetadata map[string]any
}

type LatencyMetrics struct {
	ConnectMS        int64 `json:"connect_ms,omitempty"`
	FirstAudioSentMS int64 `json:"first_audio_sent_ms,omitempty"`
	FirstPartialMS   int64 `json:"first_partial_ms,omitempty"`
	FirstFinalMS     int64 `json:"first_final_ms,omitempty"`
	CompletedMS      int64 `json:"completed_ms,omitempty"`
	TTFTMS           int64 `json:"ttft_ms,omitempty"`
}

type ProviderError struct {
	Code      string
	Message   string
	Retryable bool
}

func (e ProviderError) Error() string {
	return e.Message
}

func ParamInt(params map[string]any, key string, def int) int {
	v, ok := params[key]
	if !ok || v == nil {
		return def
	}
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	default:
		return def
	}
}

func ParamString(params map[string]any, key string, def string) string {
	v, ok := params[key]
	if !ok || v == nil {
		return def
	}
	s, ok := v.(string)
	if !ok {
		return def
	}
	return s
}

func ParamBool(params map[string]any, key string, def bool) bool {
	v, ok := params[key]
	if !ok || v == nil {
		return def
	}
	b, ok := v.(bool)
	if !ok {
		return def
	}
	return b
}
