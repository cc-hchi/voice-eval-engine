# Voice Evaluation Engine Design

## 1. Scope

This project is a local Go backend service for benchmarking real-time
speech-to-text providers for dictation-style products similar to Typeless or
Wispr.

The MVP compares exactly two provider families:

- OpenAI
- Deepgram

An evaluation target is not only a provider. It is a provider plus model plus a
parameter set. For example, these are three different targets:

- `openai-commit-500`: OpenAI with `commit_interval_ms=500`
- `openai-commit-1000`: OpenAI with `commit_interval_ms=1000`
- `deepgram-nova3-multi-300`: Deepgram Nova-3 with `language=multi`,
  `endpointing_ms=300`

The backend exposes HTTP APIs for submitting evaluation runs and querying
status/reports. There is no CLI in the MVP. SQLite is accessed only by the
backend process.

## 2. Non-Goals

- No hosted web UI.
- No CLI.
- No external queue system.
- No dataset downloader in the initial MVP.
- No security hardening for API keys. API keys may be stored in SQLite in
  plaintext.
- No production authentication on local HTTP APIs.
- No task timeout in MVP, although worker leases still protect crash recovery.
- No provider beyond OpenAI and Deepgram.

## 3. Runtime Architecture

```text
HTTP client
  -> Go backend HTTP API
  -> SQLite
      eval_runs
      eval_targets
      samples
      audio_assets
      tasks
      attempts
      transcript_events
      results
      metric_values
  -> background run reconciler
  -> background task workers
  -> provider WebSocket APIs
      OpenAI Realtime transcription
      Deepgram live streaming
```

The backend process owns all state transitions:

- Request handling writes new `eval_runs`.
- The reconciler expands submitted runs into targets, samples, audio assets, and
  tasks.
- Workers claim pending tasks, normalize audio, stream audio to providers, save
  raw/normalized events, compute results, and update run status.
- A sweeper repairs stale leases after process crashes or worker failures.

## 4. Service Configuration

The service starts with a required config file:

```bash
voice-eval-server --config config.yaml
```

No environment override is required for MVP.

Example:

```yaml
server:
  listen: "127.0.0.1:8765"

database:
  path: ".voice-eval/eval.db"

worker:
  concurrency: 4
  lease_seconds: 300
  lease_extend_interval_seconds: 60
  max_attempts: 3
  claim_batch_size: 1

provider_limits:
  openai: 2
  deepgram: 2

reconciler:
  interval_seconds: 2

sweeper:
  interval_seconds: 5

audio:
  cache_dir: ".voice-eval/cache/audio"
  normalized_sample_rate: 24000
  normalized_channels: 1
  normalized_format: "s16le"
```

Provider concurrency is controlled at provider level, not by eval request.

## 5. HTTP API

All APIs use `/api/v1`.

### 5.1 Response Envelope

Success:

```json
{
  "data": {},
  "error": null
}
```

Failure:

```json
{
  "data": null,
  "error": {
    "code": "invalid_request",
    "message": "human readable message",
    "details": {}
  }
}
```

### 5.2 Submit Run

```http
POST /api/v1/runs
Content-Type: application/json
```

Request:

```json
{
  "priority": 0,
  "repetitions": 3,
  "targets": [
    {
      "id": "openai-commit-500",
      "provider": "openai",
      "model": "gpt-realtime-whisper",
      "api_key": "sk-...",
      "params": {
        "commit_interval_ms": 500,
        "chunk_ms": 100
      },
      "pricing": {
        "unit": "audio_minute",
        "usd_per_unit": 0.017
      }
    },
    {
      "id": "deepgram-nova3-multi-300",
      "provider": "deepgram",
      "model": "nova-3",
      "api_key": "...",
      "params": {
        "language": "multi",
        "endpointing_ms": 300,
        "interim_results": true,
        "chunk_ms": 100
      },
      "pricing": {
        "unit": "audio_minute",
        "usd_per_unit": 0.0077
      }
    }
  ],
  "samples": [
    {
      "id": "sample-001",
      "audio_path": "/absolute/path/to/audio.wav",
      "language": "en",
      "ground_truth": "hello world",
      "tags": ["demo"]
    }
  ]
}
```

Submit response:

```json
{
  "data": {
    "run_id": 1,
    "status": "submitted"
  },
  "error": null
}
```

Submit must be fast. It only performs lightweight validation and inserts one row
into `eval_runs`.

Submit validation:

- Request must be valid JSON.
- `targets` must be non-empty.
- `samples` must be non-empty.
- `repetitions` defaults to `1`; it must be positive if provided.
- `priority` defaults to `0`; larger value means higher priority.
- `target.id` and `sample.id` must match:
  `^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`
- IDs must be unique within the submitted run.
- `provider` must be exactly `openai` or `deepgram`.
- `api_key` is required.
- `audio_path` must be absolute, must exist, and must be a file.
- `ground_truth` is required and must be non-empty.
- Provider-specific param values are not validated at submit time.
- Unknown provider param keys do not fail submit. They fail during worker
  execution for the affected target tasks.

The original request JSON is stored in `eval_runs.request_json`.

### 5.3 Get Run

```http
GET /api/v1/runs/{run_id}
```

Returns run status, task counts, timestamps, and last error if any.

### 5.4 List Tasks

```http
GET /api/v1/runs/{run_id}/tasks
```

Returns task rows with target/sample IDs, status, attempt count, and last error.

### 5.5 Get Report

```http
GET /api/v1/runs/{run_id}/report
```

Returns partial aggregation for in-progress runs and full aggregation for
completed runs.

The response includes:

- run summary
- task counts
- target leaderboard
- per-target aggregate metrics
- per-sample/per-target results
- failed task summaries

### 5.6 Cancel Run

```http
POST /api/v1/runs/{run_id}/cancel
```

Behavior:

- `pending` tasks become `canceled`.
- `running` tasks get `cancel_requested=true`.
- Workers observe cancellation through context and mark current attempt
  `canceled`.
- The run becomes `canceled` after all running work settles.

## 6. State Machines

### 6.1 Run Status

```text
submitted -> preparing -> queued -> running -> completed
submitted -> preparing -> queued -> running -> completed_with_failures
submitted/preparing/queued/running -> failed
submitted/preparing/queued/running -> canceled
```

Meaning:

- `submitted`: request has been accepted; no tasks are guaranteed to exist yet.
- `preparing`: reconciler is expanding request into DB rows.
- `queued`: tasks exist but none are running.
- `running`: at least one task is running or succeeded/failed while others are
  still non-terminal.
- `completed`: all tasks succeeded.
- `completed_with_failures`: at least one task succeeded and at least one task
  failed/canceled.
- `failed`: no task succeeded, or prepare failed before task creation.
- `canceled`: run was canceled.

Run status is stored in DB and recomputed after task transitions. A background
recompute loop repairs drift every few seconds.

### 6.2 Task Status

Core task states:

```text
pending -> running -> succeeded
pending -> running -> pending
pending -> running -> failed
pending/running -> canceled
```

Retry is expressed by fields, not by a status:

- `attempt_count`
- `max_attempts`
- `next_attempt_after`
- `last_error_code`
- `last_error_message`
- `locked_by`
- `locked_until`

Derived states:

- Waiting retry: `status='pending' AND next_attempt_after > now()`
- Claimable: `status='pending' AND next_attempt_after <= now()`
- Stale running: `status='running' AND locked_until < now()`

### 6.3 Attempt Status

```text
running -> succeeded
running -> failed
running -> canceled
```

Every real execution attempt creates one `attempts` row.

`attempt_count` increments when a worker successfully claims a task. A worker
crash after claim still consumes an attempt.

## 7. Database Schema

SQLite is used with WAL mode enabled.

### 7.1 `eval_runs`

```sql
CREATE TABLE eval_runs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  status TEXT NOT NULL,
  priority INTEGER NOT NULL DEFAULT 0,
  repetitions INTEGER NOT NULL DEFAULT 1,
  request_json TEXT NOT NULL,
  report_json TEXT,
  last_error_code TEXT,
  last_error_message TEXT,
  created_at DATETIME NOT NULL,
  updated_at DATETIME NOT NULL,
  prepared_at DATETIME,
  started_at DATETIME,
  finished_at DATETIME,
  canceled_at DATETIME
);

CREATE INDEX idx_eval_runs_status_priority
  ON eval_runs(status, priority DESC, created_at ASC);
```

### 7.2 `eval_targets`

```sql
CREATE TABLE eval_targets (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id INTEGER NOT NULL,
  target_id TEXT NOT NULL,
  provider TEXT NOT NULL,
  model TEXT NOT NULL,
  api_key TEXT NOT NULL,
  params_json TEXT NOT NULL,
  pricing_json TEXT,
  created_at DATETIME NOT NULL,
  UNIQUE(run_id, target_id),
  FOREIGN KEY(run_id) REFERENCES eval_runs(id)
);
```

No target hash is needed. Two targets with identical provider/model/params but
different `target_id` are different evaluation targets.

### 7.3 `samples`

```sql
CREATE TABLE samples (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id INTEGER NOT NULL,
  sample_id TEXT NOT NULL,
  audio_path TEXT NOT NULL,
  language TEXT,
  ground_truth TEXT NOT NULL,
  tags_json TEXT,
  audio_asset_id INTEGER,
  created_at DATETIME NOT NULL,
  UNIQUE(run_id, sample_id),
  FOREIGN KEY(run_id) REFERENCES eval_runs(id),
  FOREIGN KEY(audio_asset_id) REFERENCES audio_assets(id)
);
```

### 7.4 `audio_assets`

```sql
CREATE TABLE audio_assets (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  original_path TEXT NOT NULL,
  file_size INTEGER NOT NULL,
  mtime_unix INTEGER NOT NULL,
  sha256 TEXT,
  duration_ms INTEGER,
  normalized_path TEXT,
  normalized_format TEXT,
  status TEXT NOT NULL,
  locked_by TEXT,
  locked_until DATETIME,
  error_code TEXT,
  error_message TEXT,
  created_at DATETIME NOT NULL,
  updated_at DATETIME NOT NULL,
  UNIQUE(original_path, file_size, mtime_unix)
);
```

Audio assets are deduped by `original_path + file_size + mtime_unix` at submit
and prepare time. The worker computes SHA256 and duration when ensuring the
asset is normalized.

Asset statuses:

```text
pending -> normalizing -> ready
pending -> normalizing -> failed
normalizing -> pending   // stale lease repaired by sweeper
```

### 7.5 `tasks`

```sql
CREATE TABLE tasks (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id INTEGER NOT NULL,
  sample_id INTEGER NOT NULL,
  target_id INTEGER NOT NULL,
  repetition INTEGER NOT NULL,
  status TEXT NOT NULL,
  priority INTEGER NOT NULL DEFAULT 0,
  attempt_count INTEGER NOT NULL DEFAULT 0,
  max_attempts INTEGER NOT NULL,
  next_attempt_after DATETIME,
  locked_by TEXT,
  locked_until DATETIME,
  cancel_requested BOOLEAN NOT NULL DEFAULT 0,
  last_error_code TEXT,
  last_error_message TEXT,
  created_at DATETIME NOT NULL,
  updated_at DATETIME NOT NULL,
  started_at DATETIME,
  finished_at DATETIME,
  UNIQUE(run_id, sample_id, target_id, repetition),
  FOREIGN KEY(run_id) REFERENCES eval_runs(id),
  FOREIGN KEY(sample_id) REFERENCES samples(id),
  FOREIGN KEY(target_id) REFERENCES eval_targets(id)
);

CREATE INDEX idx_tasks_claim
  ON tasks(status, priority DESC, next_attempt_after, created_at, id);

CREATE INDEX idx_tasks_run_status
  ON tasks(run_id, status);
```

### 7.6 `attempts`

```sql
CREATE TABLE attempts (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  task_id INTEGER NOT NULL,
  attempt_no INTEGER NOT NULL,
  status TEXT NOT NULL,
  worker_id TEXT NOT NULL,
  started_at DATETIME NOT NULL,
  finished_at DATETIME,
  error_code TEXT,
  error_message TEXT,
  retryable BOOLEAN,
  FOREIGN KEY(task_id) REFERENCES tasks(id)
);

CREATE UNIQUE INDEX idx_attempts_task_no
  ON attempts(task_id, attempt_no);
```

### 7.7 `transcript_events`

```sql
CREATE TABLE transcript_events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  attempt_id INTEGER NOT NULL,
  seq INTEGER NOT NULL,
  provider TEXT NOT NULL,
  provider_event_type TEXT,
  normalized_type TEXT NOT NULL,
  elapsed_ms INTEGER NOT NULL,
  text TEXT,
  is_final BOOLEAN NOT NULL DEFAULT 0,
  raw_json TEXT,
  created_at DATETIME NOT NULL,
  FOREIGN KEY(attempt_id) REFERENCES attempts(id)
);

CREATE INDEX idx_transcript_events_attempt_seq
  ON transcript_events(attempt_id, seq);
```

`raw_json` is stored as plain text and is not compressed.

Normalized event types:

```text
partial
final
speech_start
speech_end
metadata
error
```

### 7.8 `results`

```sql
CREATE TABLE results (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  task_id INTEGER NOT NULL UNIQUE,
  attempt_id INTEGER NOT NULL,
  transcript TEXT NOT NULL,
  latency_json TEXT NOT NULL,
  cost_json TEXT,
  error_code TEXT,
  error_message TEXT,
  created_at DATETIME NOT NULL,
  FOREIGN KEY(task_id) REFERENCES tasks(id),
  FOREIGN KEY(attempt_id) REFERENCES attempts(id)
);
```

### 7.9 `metric_values`

```sql
CREATE TABLE metric_values (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  task_id INTEGER NOT NULL,
  metric_name TEXT NOT NULL,
  metric_value REAL,
  metric_json TEXT,
  created_at DATETIME NOT NULL,
  UNIQUE(task_id, metric_name),
  FOREIGN KEY(task_id) REFERENCES tasks(id)
);
```

## 8. Reconciler

The reconciler runs continuously.

Pseudo-code:

```go
for {
    runs := db.ListRunsByStatus("submitted", "preparing")
    for _, run := range runs {
        reconcileRun(ctx, run)
    }
    sleep(config.Reconciler.Interval)
}
```

`reconcileRun` is idempotent:

```text
begin transaction
mark run preparing
parse request_json
insert audio_assets with ON CONFLICT DO NOTHING
insert samples with UNIQUE(run_id, sample_id)
insert eval_targets with UNIQUE(run_id, target_id)
insert tasks for every sample x target x repetition with UNIQUE constraint
mark run queued
commit
```

If prepare fails:

```text
run.status = failed
run.last_error_code = prepare_failed
run.last_error_message = ...
```

## 9. Worker

Workers run inside the backend process. Each worker repeatedly claims one task,
executes it, and updates DB.

### 9.1 Claim Query

Only `pending` tasks are claimable. Stale `running` tasks are repaired by the
sweeper, not by the claim query.

Claim order:

```text
priority DESC, created_at ASC, id ASC
```

Claim pseudo-SQL:

```sql
SELECT id
FROM tasks
WHERE status = 'pending'
  AND attempt_count < max_attempts
  AND (next_attempt_after IS NULL OR next_attempt_after <= CURRENT_TIMESTAMP)
ORDER BY priority DESC, created_at ASC, id ASC
LIMIT 1;
```

The selected task is updated in the same transaction:

```text
status = running
attempt_count = attempt_count + 1
locked_by = worker_id
locked_until = now + lease_seconds
started_at = COALESCE(started_at, now)
```

Then an `attempts` row is inserted with `status=running`.

### 9.2 Lease Renewal

While executing a task, the worker extends `locked_until` every
`lease_extend_interval_seconds`. There is no task timeout in MVP.

### 9.3 Provider Limits

Before calling a provider, the worker acquires a provider-level semaphore:

```text
openai limit = config.provider_limits.openai
deepgram limit = config.provider_limits.deepgram
```

Different targets under the same provider share the same provider limit.

### 9.4 Retry

Retryable errors:

- network errors
- provider 429
- provider 5xx
- transient WebSocket close
- stale audio normalization lock

Non-retryable errors:

- unknown param key
- provider auth error
- provider bad request
- audio normalization failure
- unsupported provider, although submit should prevent this
- internal data corruption

Backoff:

```text
attempt 1 retry delay: 5s
attempt 2 retry delay: 30s
attempt 3 retry delay: 2m
jitter: +/-20%
```

If `attempt_count >= max_attempts`, the task becomes `failed`.

## 10. Sweeper

The sweeper repairs stale leases:

- `running` tasks with expired `locked_until` become `pending` if attempts
  remain, otherwise `failed`.
- `normalizing` audio assets with expired `locked_until` become `pending`.
- runs in non-terminal states are periodically recomputed from tasks.

## 11. Audio Pipeline

Submit only checks that `audio_path` is an absolute path and exists.

The worker ensures audio is normalized before provider execution:

```text
original file
  -> stat path
  -> compute sha256
  -> ffprobe duration
  -> ffmpeg normalize
  -> 24kHz mono s16le PCM
  -> cache normalized file
```

The normalized cache key is derived from the `audio_assets` row and desired
format.

Recommended ffmpeg command shape:

```bash
ffmpeg -y -i "$INPUT" -ac 1 -ar 24000 -f s16le "$OUTPUT"
```

`ffprobe` is used to derive duration. If duration cannot be determined, the
worker may compute duration from normalized PCM size:

```text
duration_ms = bytes / (sample_rate * channels * 2) * 1000
```

Audio streaming uses chunks:

```text
chunk_ms default = 100
bytes_per_chunk = sample_rate * channels * 2 * chunk_ms / 1000
```

Audio is paced in real time:

```text
send 100ms audio
sleep 100ms
```

This preserves meaningful TTFT comparisons for dictation use cases.

## 12. Provider Interface

```go
type Provider interface {
    Name() string
    ValidateParams(params map[string]any) error
    TranscribeStream(ctx context.Context, req TranscribeRequest, sink EventSink) (TranscribeResult, error)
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
    GroundTruth    string
}

type TranscriptEvent struct {
    ProviderEventType string
    NormalizedType    string
    ElapsedMs         int64
    Text              string
    IsFinal           bool
    RawJSON           []byte
}

type TranscribeResult struct {
    Transcript string
    Latency    LatencyMetrics
    ProviderMetadata map[string]any
}
```

The worker calls `ValidateParams` after claim. Unknown param keys fail the task.
Param values are not deeply validated before provider execution.

## 13. OpenAI Adapter

Allowed params:

- `commit_interval_ms`
- `chunk_ms`
- `language`
- `prompt`
- `noise_reduction`

Defaults:

- `commit_interval_ms = 1000`
- `chunk_ms = 100`

Execution:

```text
connect WebSocket realtime transcription session
configure transcription session
append base64 PCM chunks with input_audio_buffer.append
every commit_interval_ms send input_audio_buffer.commit
record delta events as partial
record completed events as final
after all audio is sent, commit remaining buffer
wait for final completion events
close connection
```

Final transcript:

```text
sort completed events by first-seen seq
take completed.transcript for each item
join with spaces
```

Delta events are used for TTFT and partial churn, not final transcript scoring.

Latency:

- `connect_ms`
- `first_audio_sent_ms`
- `first_partial_ms`
- `first_final_ms`
- `completed_ms`
- `ttft_ms = first_non_empty_partial_or_final - first_audio_sent`

## 14. Deepgram Adapter

Allowed params:

- `chunk_ms`
- `language`
- `endpointing_ms`
- `interim_results`
- `utterance_end_ms`
- `vad_events`
- `smart_format`
- `keyterms`

Defaults:

- `chunk_ms = 100`
- `interim_results = true`

If `language` is omitted or set to `auto`, the adapter uses the sample language
from the submitted sample row. This is important for mixed-language benchmark
runs where each sample has a single dominant language.

Execution:

```text
connect wss://api.deepgram.com/v1/listen
send normalized PCM chunks as binary WebSocket frames
read JSON events concurrently
store interim transcripts as partial
store is_final=true alternatives[0].transcript as final
store speech_final / UtteranceEnd / SpeechStarted as boundary events
close after all audio is sent and final messages are received
```

Final transcript:

```text
take alternatives[0].transcript where is_final=true
order by received seq
join with spaces
```

`speech_final` is recorded as a boundary signal but does not decide final
transcript assembly.

## 15. Scoring

Metric computation is extensible:

```go
type Metric interface {
    Name() string
    RequiresGroundTruth() bool
    Compute(ctx MetricContext) (MetricValue, error)
}
```

MVP metrics:

- `MER`: mixed error rate, primary content accuracy metric
- `WER`: word error rate
- `CER`: character error rate
- `TTFT`: time to first non-empty partial/final transcript
- `TimeToFinal`: time to completed transcript
- `RTF`: real-time factor, total processing time divided by audio duration
- `PartialChurn`: amount of interim transcript rewriting
- `CostUSD`: audio duration minutes multiplied by configured price

Ground truth is required for MVP.

### 15.1 Text Normalization

Accuracy metrics use normalized text:

- lowercase English
- collapse whitespace
- remove most punctuation for content accuracy
- keep raw transcript and raw ground truth in DB
- Chinese Han characters are tokenized character by character
- English and numbers are tokenized as contiguous tokens

No simplified/traditional Chinese conversion in MVP.

### 15.2 MER

MER uses a mixed tokenizer:

```text
"今天 we review product roadmap"
-> ["今", "天", "we", "review", "product", "roadmap"]
```

Then Levenshtein distance is computed:

```text
MER = (substitutions + insertions + deletions) / reference_token_count
```

### 15.3 Cost

Cost is based on original audio duration, not provider wall-clock time:

```text
CostUSD = duration_minutes * pricing.usd_per_unit
```

If pricing is absent, cost is `null` and excluded from overall score.

## 16. Report Aggregation

Report is generated on demand for any run. When a run reaches terminal state,
the backend also materializes `eval_runs.report_json`.

Target-level aggregation includes:

- success rate
- failed task count
- MER mean/p50/p95/min/max
- WER mean/p50/p95/min/max
- CER mean/p50/p95/min/max
- TTFT mean/p50/p95/min/max
- TimeToFinal mean/p50/p95/min/max
- RTF mean/p50/p95/min/max
- CostUSD total and mean

Leaderboard default sort:

```text
overall_score DESC
MER ASC
TTFT p50 ASC
CostUSD mean ASC
```

Overall score is a simple MVP formula:

```text
accuracy_score = 1 - mean(MER)
latency_score = target-normalized inverse TTFT p50
cost_score = target-normalized inverse mean cost
overall = 0.60 * accuracy_score + 0.30 * latency_score + 0.10 * cost_score
```

If a target success rate is below 90%, mark its overall score as unreliable in
the report while still showing raw metrics.

If all tasks fail, run status is `failed`.
If some tasks succeed and some fail, run status is `completed_with_failures`.

## 17. Error Codes

Common error codes:

- `invalid_request`
- `prepare_failed`
- `unknown_param`
- `unsupported_provider`
- `provider_auth_error`
- `provider_rate_limited`
- `provider_server_error`
- `provider_bad_request`
- `network_error`
- `audio_normalize_error`
- `audio_asset_busy`
- `internal_error`
- `canceled`

Each task and attempt stores:

- `error_code`
- `error_message`
- `retryable`

## 18. Go Package Layout

```text
cmd/server
internal/api
internal/config
internal/db
internal/model
internal/reconciler
internal/worker
internal/provider
internal/provider/openai
internal/provider/deepgram
internal/audio
internal/scoring
internal/report
internal/clock
internal/logging
```

Responsibilities:

- `cmd/server`: process entrypoint, config loading, component wiring
- `internal/api`: HTTP routes, request/response schemas
- `internal/config`: service config parser and validation
- `internal/db`: migrations, queries, transactions
- `internal/model`: shared domain structs and status constants
- `internal/reconciler`: run expansion into targets/samples/tasks
- `internal/worker`: task claim, lease, attempt lifecycle, retry
- `internal/provider`: provider interface and shared event types
- `internal/provider/openai`: OpenAI Realtime transcription adapter
- `internal/provider/deepgram`: Deepgram streaming adapter
- `internal/audio`: ffprobe/ffmpeg normalization and audio asset locks
- `internal/scoring`: tokenization, edit distance, metric registry
- `internal/report`: aggregation and leaderboard
- `internal/clock`: testable time source
- `internal/logging`: structured logs

## 19. Tests

### 19.1 Unit Tests

- request validation
- ID validation
- run state aggregation
- task retry/backoff decision
- claim ordering
- metric tokenizers
- MER/WER/CER edit distance
- report aggregation
- provider param key validation

### 19.2 DB Tests

- migrations apply cleanly
- reconciler idempotency
- unique constraints prevent duplicate targets/samples/tasks
- task claim increments `attempt_count`
- stale task sweeper returns tasks to `pending`
- audio asset lock prevents duplicate normalization

### 19.3 Provider Tests

Provider adapters should be tested against mock WebSocket servers by default.

Live provider tests are opt-in and should not run in normal test runs:

```bash
VOICE_EVAL_LIVE=1 go test ./internal/provider/openai ./internal/provider/deepgram
```

### 19.4 Audio Tests

Audio normalization tests require `ffmpeg` and `ffprobe`. If absent, skip those
tests.

## 20. MVP Implementation Order

1. Project scaffolding and config loader.
2. SQLite migrations and DB helper layer.
3. HTTP API for submit/get run/list tasks/get report/cancel.
4. Reconciler that expands `eval_runs.request_json`.
5. Worker claim/lease/attempt lifecycle without real providers.
6. Audio asset normalization and cache.
7. Scoring package: tokenizer, MER/WER/CER.
8. Mock provider adapter for end-to-end tests.
9. Deepgram adapter.
10. OpenAI adapter.
11. Report aggregation and materialized report.
12. Examples and curl-based demo instructions.

## 21. Example Demo Flow

Start service:

```bash
go run ./cmd/server --config config.yaml
```

Submit run:

```bash
curl -sS -X POST http://127.0.0.1:8765/api/v1/runs \
  -H 'Content-Type: application/json' \
  -d @examples/submit-demo.json
```

Check status:

```bash
curl -sS http://127.0.0.1:8765/api/v1/runs/1
```

Check report:

```bash
curl -sS http://127.0.0.1:8765/api/v1/runs/1/report
```
