package openai

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/coder/websocket"

	"voice-eval-engine/internal/provider"
)

type Provider struct{}

type finalItem struct {
	Seq        int
	ItemID     string
	Transcript string
}

func New() *Provider {
	return &Provider{}
}

func (p *Provider) Name() string {
	return "openai"
}

func (p *Provider) ValidateParams(params map[string]any) error {
	allowed := map[string]bool{
		"commit_interval_ms": true,
		"chunk_ms":           true,
		"language":           true,
		"prompt":             true,
		"noise_reduction":    true,
		"delay":              true,
	}
	for key := range params {
		if !allowed[key] {
			return fmt.Errorf("unknown openai param %q", key)
		}
	}
	return nil
}

func (p *Provider) TranscribeStream(ctx context.Context, req provider.TranscribeRequest, sink provider.EventSink) (provider.TranscribeResult, error) {
	start := time.Now()
	header := http.Header{}
	header.Set("Authorization", "Bearer "+req.APIKey)
	conn, _, err := websocket.Dial(ctx, "wss://api.openai.com/v1/realtime?intent=transcription", &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		return provider.TranscribeResult{}, provider.ProviderError{Code: "network_error", Message: err.Error(), Retryable: true}
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")

	latency := provider.LatencyMetrics{ConnectMS: elapsed(start)}
	session := buildSessionUpdate(req)
	if err := writeJSON(ctx, conn, session); err != nil {
		return provider.TranscribeResult{}, provider.ProviderError{Code: "network_error", Message: err.Error(), Retryable: true}
	}

	doneWriting := make(chan error, 1)
	go func() {
		doneWriting <- streamOpenAIAudio(ctx, conn, req, start, &latency)
	}()
	reads := make(chan readResult, 1)
	go readLoop(ctx, conn, reads)

	var finals []finalItem
	var partial strings.Builder
	seq := 0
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
				sort.Slice(finals, func(i, j int) bool { return finals[i].Seq < finals[j].Seq })
				parts := make([]string, 0, len(finals))
				for _, item := range finals {
					if strings.TrimSpace(item.Transcript) != "" {
						parts = append(parts, strings.TrimSpace(item.Transcript))
					}
				}
				transcript := strings.Join(parts, " ")
				if transcript == "" {
					transcript = strings.TrimSpace(partial.String())
				}
				return provider.TranscribeResult{Transcript: transcript, Latency: latency}, nil
			}
			resetTimer(idleTimer, 30*time.Second)
		case read := <-reads:
			if read.Err != nil {
				if writingDone {
					latency.CompletedMS = elapsed(start)
					return provider.TranscribeResult{Transcript: joinFinals(finals, partial.String()), Latency: latency}, nil
				}
				return provider.TranscribeResult{}, provider.ProviderError{Code: "network_error", Message: read.Err.Error(), Retryable: true}
			}
			data := read.Data
			seq++
			var event map[string]any
			_ = json.Unmarshal(data, &event)
			typ, _ := event["type"].(string)
			switch typ {
			case "conversation.item.input_audio_transcription.delta":
				text, _ := event["delta"].(string)
				if strings.TrimSpace(text) != "" && latency.FirstPartialMS == 0 {
					latency.FirstPartialMS = elapsed(start)
					latency.TTFTMS = latency.FirstPartialMS - latency.FirstAudioSentMS
				}
				partial.WriteString(text)
				_ = sink.Emit(ctx, provider.TranscriptEvent{
					ProviderEventType: typ,
					NormalizedType:    "partial",
					ElapsedMS:         elapsed(start),
					Text:              text,
					IsFinal:           false,
					RawJSON:           append([]byte(nil), data...),
				})
			case "conversation.item.input_audio_transcription.completed":
				text, _ := event["transcript"].(string)
				itemID, _ := event["item_id"].(string)
				if strings.TrimSpace(text) != "" && latency.FirstFinalMS == 0 {
					latency.FirstFinalMS = elapsed(start)
					if latency.TTFTMS == 0 {
						latency.TTFTMS = latency.FirstFinalMS - latency.FirstAudioSentMS
					}
				}
				finals = append(finals, finalItem{Seq: seq, ItemID: itemID, Transcript: text})
				_ = sink.Emit(ctx, provider.TranscriptEvent{
					ProviderEventType: typ,
					NormalizedType:    "final",
					ElapsedMS:         elapsed(start),
					Text:              text,
					IsFinal:           true,
					RawJSON:           append([]byte(nil), data...),
				})
			case "error":
				_ = sink.Emit(ctx, provider.TranscriptEvent{ProviderEventType: typ, NormalizedType: "error", ElapsedMS: elapsed(start), RawJSON: append([]byte(nil), data...)})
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

func buildSessionUpdate(req provider.TranscribeRequest) map[string]any {
	transcription := map[string]any{"model": req.Model}
	if lang := provider.ParamString(req.Params, "language", ""); lang != "" {
		transcription["language"] = lang
	}
	if delay := provider.ParamString(req.Params, "delay", ""); delay != "" {
		transcription["delay"] = delay
	}
	session := map[string]any{
		"type": "transcription",
		"audio": map[string]any{
			"input": map[string]any{
				"format": map[string]any{
					"type": "audio/pcm",
					"rate": req.SampleRate,
				},
				"transcription": transcription,
			},
		},
	}
	if noise := provider.ParamString(req.Params, "noise_reduction", ""); noise != "" && noise != "none" {
		session["audio"].(map[string]any)["input"].(map[string]any)["noise_reduction"] = map[string]any{"type": noise}
	}
	return map[string]any{"type": "session.update", "session": session}
}

func streamOpenAIAudio(ctx context.Context, conn *websocket.Conn, req provider.TranscribeRequest, start time.Time, latency *provider.LatencyMetrics) error {
	chunkMS := provider.ParamInt(req.Params, "chunk_ms", 100)
	commitMS := provider.ParamInt(req.Params, "commit_interval_ms", 1000)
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
	sentMS := 0
	lastCommitMS := 0
	for {
		n, readErr := file.Read(buf)
		if n > 0 {
			if latency.FirstAudioSentMS == 0 {
				latency.FirstAudioSentMS = elapsed(start)
			}
			payload := map[string]any{
				"type":  "input_audio_buffer.append",
				"audio": base64.StdEncoding.EncodeToString(buf[:n]),
			}
			if err := writeJSON(ctx, conn, payload); err != nil {
				return err
			}
			sentMS += chunkMS
			if sentMS-lastCommitMS >= commitMS {
				if err := writeJSON(ctx, conn, map[string]any{"type": "input_audio_buffer.commit"}); err != nil {
					return err
				}
				lastCommitMS = sentMS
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
	return writeJSON(ctx, conn, map[string]any{"type": "input_audio_buffer.commit"})
}

func writeJSON(ctx context.Context, conn *websocket.Conn, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return conn.Write(ctx, websocket.MessageText, data)
}

func joinFinals(finals []finalItem, partial string) string {
	sort.Slice(finals, func(i, j int) bool { return finals[i].Seq < finals[j].Seq })
	parts := make([]string, 0, len(finals))
	for _, item := range finals {
		if strings.TrimSpace(item.Transcript) != "" {
			parts = append(parts, strings.TrimSpace(item.Transcript))
		}
	}
	if len(parts) == 0 {
		return strings.TrimSpace(partial)
	}
	return strings.Join(parts, " ")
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
