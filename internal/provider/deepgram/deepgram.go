package deepgram

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/coder/websocket"

	"voice-eval-engine/internal/provider"
)

type Provider struct{}

func New() *Provider {
	return &Provider{}
}

func (p *Provider) Name() string {
	return "deepgram"
}

func (p *Provider) ValidateParams(params map[string]any) error {
	allowed := map[string]bool{
		"chunk_ms":         true,
		"language":         true,
		"endpointing_ms":   true,
		"interim_results":  true,
		"utterance_end_ms": true,
		"vad_events":       true,
		"smart_format":     true,
		"keyterms":         true,
	}
	for key := range params {
		if !allowed[key] {
			return fmt.Errorf("unknown deepgram param %q", key)
		}
	}
	return nil
}

func (p *Provider) TranscribeStream(ctx context.Context, req provider.TranscribeRequest, sink provider.EventSink) (provider.TranscribeResult, error) {
	start := time.Now()
	u, _ := url.Parse("wss://api.deepgram.com/v1/listen")
	q := u.Query()
	q.Set("model", req.Model)
	q.Set("encoding", "linear16")
	q.Set("sample_rate", fmt.Sprint(req.SampleRate))
	q.Set("channels", fmt.Sprint(req.Channels))
	q.Set("interim_results", fmt.Sprint(provider.ParamBool(req.Params, "interim_results", true)))
	if language := provider.ParamString(req.Params, "language", ""); language != "" && language != "auto" {
		q.Set("language", language)
	} else if req.SampleLanguage != "" {
		q.Set("language", normalizeLanguage(req.SampleLanguage))
	}
	if endpoint, ok := req.Params["endpointing_ms"]; ok {
		q.Set("endpointing", fmt.Sprint(endpoint))
	}
	if utterance, ok := req.Params["utterance_end_ms"]; ok {
		q.Set("utterance_end_ms", fmt.Sprint(utterance))
	}
	if vad := provider.ParamBool(req.Params, "vad_events", false); vad {
		q.Set("vad_events", "true")
	}
	if smart := provider.ParamBool(req.Params, "smart_format", false); smart {
		q.Set("smart_format", "true")
	}
	if keyterms, ok := req.Params["keyterms"].([]any); ok {
		for _, term := range keyterms {
			q.Add("keyterm", fmt.Sprint(term))
		}
	}
	u.RawQuery = q.Encode()

	header := http.Header{}
	header.Set("Authorization", "Token "+req.APIKey)
	conn, _, err := websocket.Dial(ctx, u.String(), &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		return provider.TranscribeResult{}, provider.ProviderError{Code: "network_error", Message: err.Error(), Retryable: true}
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")
	latency := provider.LatencyMetrics{ConnectMS: elapsed(start)}

	doneWriting := make(chan error, 1)
	go func() {
		doneWriting <- streamDeepgramAudio(ctx, conn, req, start, &latency)
	}()
	reads := make(chan readResult, 1)
	go readLoop(ctx, conn, reads)

	var finals []string
	var partial strings.Builder
	writingDone := false
	idleTimer := time.NewTimer(30 * time.Second)
	defer idleTimer.Stop()
	for {
		select {
		case err := <-doneWriting:
			writingDone = true
			if err != nil {
				return provider.TranscribeResult{}, provider.ProviderError{Code: "network_error", Message: err.Error(), Retryable: true}
			}
			resetTimer(idleTimer, 3*time.Second)
		case <-idleTimer.C:
			if writingDone {
				latency.CompletedMS = elapsed(start)
				return provider.TranscribeResult{Transcript: strings.Join(finals, " "), Latency: latency}, nil
			}
			resetTimer(idleTimer, 30*time.Second)
		case read := <-reads:
			if read.Err != nil {
				if writingDone {
					latency.CompletedMS = elapsed(start)
					return provider.TranscribeResult{Transcript: strings.Join(finals, " "), Latency: latency}, nil
				}
				return provider.TranscribeResult{}, provider.ProviderError{Code: "network_error", Message: read.Err.Error(), Retryable: true}
			}
			data := read.Data
			var event map[string]any
			_ = json.Unmarshal(data, &event)
			typ, _ := event["type"].(string)
			switch typ {
			case "Results":
				text := deepgramTranscript(event)
				isFinal, _ := event["is_final"].(bool)
				if strings.TrimSpace(text) != "" && latency.FirstPartialMS == 0 {
					latency.FirstPartialMS = elapsed(start)
					latency.TTFTMS = latency.FirstPartialMS - latency.FirstAudioSentMS
				}
				normalized := "partial"
				if isFinal {
					normalized = "final"
					if strings.TrimSpace(text) != "" {
						finals = append(finals, strings.TrimSpace(text))
					}
					if latency.FirstFinalMS == 0 {
						latency.FirstFinalMS = elapsed(start)
						if latency.TTFTMS == 0 {
							latency.TTFTMS = latency.FirstFinalMS - latency.FirstAudioSentMS
						}
					}
				} else {
					partial.WriteString(text)
				}
				_ = sink.Emit(ctx, provider.TranscriptEvent{ProviderEventType: typ, NormalizedType: normalized, ElapsedMS: elapsed(start), Text: text, IsFinal: isFinal, RawJSON: append([]byte(nil), data...)})
			case "SpeechStarted":
				_ = sink.Emit(ctx, provider.TranscriptEvent{ProviderEventType: typ, NormalizedType: "speech_start", ElapsedMS: elapsed(start), RawJSON: append([]byte(nil), data...)})
			case "UtteranceEnd":
				_ = sink.Emit(ctx, provider.TranscriptEvent{ProviderEventType: typ, NormalizedType: "speech_end", ElapsedMS: elapsed(start), RawJSON: append([]byte(nil), data...)})
			default:
				_ = sink.Emit(ctx, provider.TranscriptEvent{ProviderEventType: typ, NormalizedType: "metadata", ElapsedMS: elapsed(start), RawJSON: append([]byte(nil), data...)})
			}
			if writingDone {
				resetTimer(idleTimer, 3*time.Second)
			}
		}
	}
}

type readResult struct {
	Data []byte
	Err  error
}

func readLoop(ctx context.Context, conn *websocket.Conn, out chan<- readResult) {
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			out <- readResult{Err: err}
			return
		}
		out <- readResult{Data: append([]byte(nil), data...)}
	}
}

func streamDeepgramAudio(ctx context.Context, conn *websocket.Conn, req provider.TranscribeRequest, start time.Time, latency *provider.LatencyMetrics) error {
	chunkMS := provider.ParamInt(req.Params, "chunk_ms", 100)
	chunkBytes := req.SampleRate * req.Channels * 2 * chunkMS / 1000
	if chunkBytes <= 0 {
		chunkBytes = 4800
	}
	file, err := os.Open(req.AudioPCMPath)
	if err != nil {
		return err
	}
	defer file.Close()
	buf := make([]byte, chunkBytes)
	for {
		n, readErr := file.Read(buf)
		if n > 0 {
			if latency.FirstAudioSentMS == 0 {
				latency.FirstAudioSentMS = elapsed(start)
			}
			if err := conn.Write(ctx, websocket.MessageBinary, buf[:n]); err != nil {
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(chunkMS) * time.Millisecond):
			}
		}
		if readErr != nil {
			break
		}
	}
	finalize, _ := json.Marshal(map[string]any{"type": "Finalize"})
	return conn.Write(ctx, websocket.MessageText, finalize)
}

func deepgramTranscript(event map[string]any) string {
	channel, ok := event["channel"].(map[string]any)
	if !ok {
		return ""
	}
	alts, ok := channel["alternatives"].([]any)
	if !ok || len(alts) == 0 {
		return ""
	}
	alt, ok := alts[0].(map[string]any)
	if !ok {
		return ""
	}
	text, _ := alt["transcript"].(string)
	return text
}

func normalizeLanguage(language string) string {
	switch language {
	case "zh", "zh-CN", "cmn_hans_cn":
		return "zh-CN"
	case "en", "en-US", "en_us":
		return "en"
	default:
		return language
	}
}

func resetTimer(timer *time.Timer, d time.Duration) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	timer.Reset(d)
}

func elapsed(start time.Time) int64 {
	return time.Since(start).Milliseconds()
}
