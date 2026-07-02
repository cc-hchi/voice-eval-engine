package config

import (
	"errors"
	"fmt"
	"os"
	"time"

	"gopkg.in/yaml.v3"
)

type Config struct {
	Server         ServerConfig   `yaml:"server"`
	Database       DatabaseConfig `yaml:"database"`
	Worker         WorkerConfig   `yaml:"worker"`
	ProviderLimits map[string]int `yaml:"provider_limits"`
	Reconciler     IntervalConfig `yaml:"reconciler"`
	Sweeper        IntervalConfig `yaml:"sweeper"`
	Audio          AudioConfig    `yaml:"audio"`
}

type ServerConfig struct {
	Listen string `yaml:"listen"`
}

type DatabaseConfig struct {
	Path string `yaml:"path"`
}

type WorkerConfig struct {
	Concurrency                int `yaml:"concurrency"`
	LeaseSeconds               int `yaml:"lease_seconds"`
	LeaseExtendIntervalSeconds int `yaml:"lease_extend_interval_seconds"`
	MaxAttempts                int `yaml:"max_attempts"`
	ClaimBatchSize             int `yaml:"claim_batch_size"`
}

type IntervalConfig struct {
	IntervalSeconds int `yaml:"interval_seconds"`
}

type AudioConfig struct {
	CacheDir             string `yaml:"cache_dir"`
	NormalizedSampleRate int    `yaml:"normalized_sample_rate"`
	NormalizedChannels   int    `yaml:"normalized_channels"`
	NormalizedFormat     string `yaml:"normalized_format"`
}

func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return Config{}, err
	}
	cfg.setDefaults()
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c *Config) setDefaults() {
	if c.Server.Listen == "" {
		c.Server.Listen = "127.0.0.1:8765"
	}
	if c.Worker.Concurrency == 0 {
		c.Worker.Concurrency = 4
	}
	if c.Worker.LeaseSeconds == 0 {
		c.Worker.LeaseSeconds = 300
	}
	if c.Worker.LeaseExtendIntervalSeconds == 0 {
		c.Worker.LeaseExtendIntervalSeconds = 60
	}
	if c.Worker.MaxAttempts == 0 {
		c.Worker.MaxAttempts = 3
	}
	if c.Worker.ClaimBatchSize == 0 {
		c.Worker.ClaimBatchSize = 1
	}
	if c.ProviderLimits == nil {
		c.ProviderLimits = map[string]int{"openai": 2, "deepgram": 2}
	}
	if c.Reconciler.IntervalSeconds == 0 {
		c.Reconciler.IntervalSeconds = 2
	}
	if c.Sweeper.IntervalSeconds == 0 {
		c.Sweeper.IntervalSeconds = 5
	}
	if c.Audio.CacheDir == "" {
		c.Audio.CacheDir = ".voice-eval/cache/audio"
	}
	if c.Audio.NormalizedSampleRate == 0 {
		c.Audio.NormalizedSampleRate = 24000
	}
	if c.Audio.NormalizedChannels == 0 {
		c.Audio.NormalizedChannels = 1
	}
	if c.Audio.NormalizedFormat == "" {
		c.Audio.NormalizedFormat = "s16le"
	}
}

func (c Config) Validate() error {
	if c.Database.Path == "" {
		return errors.New("database.path is required")
	}
	if c.Worker.Concurrency < 1 {
		return fmt.Errorf("worker.concurrency must be positive")
	}
	if c.Worker.MaxAttempts < 1 {
		return fmt.Errorf("worker.max_attempts must be positive")
	}
	if c.Worker.LeaseSeconds < 1 {
		return fmt.Errorf("worker.lease_seconds must be positive")
	}
	if c.Audio.NormalizedSampleRate != 24000 {
		return fmt.Errorf("audio.normalized_sample_rate must be 24000 for MVP")
	}
	if c.Audio.NormalizedChannels != 1 {
		return fmt.Errorf("audio.normalized_channels must be 1 for MVP")
	}
	if c.Audio.NormalizedFormat != "s16le" {
		return fmt.Errorf("audio.normalized_format must be s16le for MVP")
	}
	for _, name := range []string{"openai", "deepgram"} {
		if c.ProviderLimits[name] < 1 {
			return fmt.Errorf("provider_limits.%s must be positive", name)
		}
	}
	return nil
}

func (w WorkerConfig) LeaseDuration() time.Duration {
	return time.Duration(w.LeaseSeconds) * time.Second
}

func (w WorkerConfig) LeaseExtendInterval() time.Duration {
	return time.Duration(w.LeaseExtendIntervalSeconds) * time.Second
}

func (i IntervalConfig) Duration() time.Duration {
	return time.Duration(i.IntervalSeconds) * time.Second
}
