package audio

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"voice-eval-engine/internal/config"
	"voice-eval-engine/internal/db"
	"voice-eval-engine/internal/model"
)

type Service struct {
	store *db.Store
	cfg   config.AudioConfig
}

type NormalizedAsset struct {
	Path       string
	DurationMS int64
	SampleRate int
	Channels   int
}

type Error struct {
	Code      string
	Message   string
	Retryable bool
}

func (e Error) Error() string {
	return e.Message
}

func NewService(store *db.Store, cfg config.AudioConfig) *Service {
	return &Service{store: store, cfg: cfg}
}

func (s *Service) EnsureNormalized(ctx context.Context, assetID int64, workerID string, lease time.Duration) (NormalizedAsset, error) {
	for {
		asset, err := s.store.GetAudioAsset(ctx, assetID)
		if err != nil {
			return NormalizedAsset{}, err
		}
		switch asset.Status {
		case model.AudioReady:
			if asset.NormalizedPath == nil || asset.DurationMS == nil {
				return NormalizedAsset{}, Error{Code: "audio_normalize_error", Message: "ready audio asset missing normalized metadata", Retryable: false}
			}
			return NormalizedAsset{
				Path:       *asset.NormalizedPath,
				DurationMS: *asset.DurationMS,
				SampleRate: s.cfg.NormalizedSampleRate,
				Channels:   s.cfg.NormalizedChannels,
			}, nil
		case model.AudioFailed:
			msg := "audio normalization failed"
			if asset.ErrorMessage != nil {
				msg = *asset.ErrorMessage
			}
			return NormalizedAsset{}, Error{Code: "audio_normalize_error", Message: msg, Retryable: false}
		case model.AudioNormalizing:
			select {
			case <-ctx.Done():
				return NormalizedAsset{}, ctx.Err()
			case <-time.After(500 * time.Millisecond):
				continue
			}
		case model.AudioPending:
			claimed, ok, err := s.store.ClaimAudioAsset(ctx, assetID, workerID, lease)
			if err != nil {
				return NormalizedAsset{}, err
			}
			if !ok {
				continue
			}
			return s.normalizeClaimed(ctx, claimed, workerID)
		default:
			return NormalizedAsset{}, Error{Code: "audio_normalize_error", Message: fmt.Sprintf("unknown audio asset status %q", asset.Status), Retryable: false}
		}
	}
}

func (s *Service) normalizeClaimed(ctx context.Context, asset model.AudioAsset, workerID string) (NormalizedAsset, error) {
	if err := os.MkdirAll(s.cfg.CacheDir, 0o755); err != nil {
		_ = s.store.MarkAudioAssetFailed(ctx, asset.ID, workerID, "audio_normalize_error", err.Error())
		return NormalizedAsset{}, Error{Code: "audio_normalize_error", Message: err.Error(), Retryable: false}
	}

	hash, err := fileSHA256(asset.OriginalPath)
	if err != nil {
		_ = s.store.MarkAudioAssetFailed(ctx, asset.ID, workerID, "audio_normalize_error", err.Error())
		return NormalizedAsset{}, Error{Code: "audio_normalize_error", Message: err.Error(), Retryable: false}
	}

	outPath := filepath.Join(s.cfg.CacheDir, fmt.Sprintf("%d-%s.pcm", asset.ID, hash[:16]))
	if err := runFFmpeg(ctx, asset.OriginalPath, outPath, s.cfg.NormalizedSampleRate, s.cfg.NormalizedChannels); err != nil {
		_ = s.store.MarkAudioAssetFailed(ctx, asset.ID, workerID, "audio_normalize_error", err.Error())
		return NormalizedAsset{}, Error{Code: "audio_normalize_error", Message: err.Error(), Retryable: false}
	}

	durationMS, err := probeDurationMS(ctx, asset.OriginalPath)
	if err != nil || durationMS <= 0 {
		durationMS, err = pcmDurationMS(outPath, s.cfg.NormalizedSampleRate, s.cfg.NormalizedChannels)
		if err != nil {
			_ = s.store.MarkAudioAssetFailed(ctx, asset.ID, workerID, "audio_normalize_error", err.Error())
			return NormalizedAsset{}, Error{Code: "audio_normalize_error", Message: err.Error(), Retryable: false}
		}
	}

	if err := s.store.MarkAudioAssetReady(ctx, asset.ID, workerID, hash, durationMS, outPath, s.cfg.NormalizedFormat); err != nil {
		return NormalizedAsset{}, err
	}
	return NormalizedAsset{
		Path:       outPath,
		DurationMS: durationMS,
		SampleRate: s.cfg.NormalizedSampleRate,
		Channels:   s.cfg.NormalizedChannels,
	}, nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func runFFmpeg(ctx context.Context, input, output string, sampleRate, channels int) error {
	cmd := exec.CommandContext(ctx, "ffmpeg", "-y", "-i", input, "-ac", fmt.Sprint(channels), "-ar", fmt.Sprint(sampleRate), "-f", "s16le", output)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("ffmpeg: %w: %s", err, string(out))
	}
	return nil
}

func probeDurationMS(ctx context.Context, input string) (int64, error) {
	cmd := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-show_entries", "format=duration", "-of", "json", input)
	out, err := cmd.Output()
	if err != nil {
		return 0, err
	}
	var parsed struct {
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		return 0, err
	}
	var seconds float64
	if _, err := fmt.Sscanf(parsed.Format.Duration, "%f", &seconds); err != nil {
		return 0, err
	}
	return int64(seconds * 1000), nil
}

func pcmDurationMS(path string, sampleRate, channels int) (int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	bytesPerSecond := int64(sampleRate * channels * 2)
	if bytesPerSecond == 0 {
		return 0, errors.New("invalid audio format")
	}
	return info.Size() * 1000 / bytesPerSecond, nil
}
