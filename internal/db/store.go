package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"voice-eval-engine/internal/model"

	_ "modernc.org/sqlite"
)

type Store struct {
	db *sql.DB
}

func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	return &Store{db: db}, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) Migrate(ctx context.Context) error {
	stmts := []string{
		`PRAGMA journal_mode=WAL`,
		`PRAGMA foreign_keys=ON`,
		schema,
	}
	for _, stmt := range stmts {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) InsertRun(ctx context.Context, requestJSON string, priority, repetitions int) (int64, error) {
	now := nowText()
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO eval_runs(status, priority, repetitions, request_json, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		model.RunSubmitted, priority, repetitions, requestJSON, now, now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) GetRun(ctx context.Context, id int64) (model.Run, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, status, priority, repetitions, request_json, report_json,
		       last_error_code, last_error_message, created_at, updated_at,
		       prepared_at, started_at, finished_at, canceled_at
		FROM eval_runs WHERE id = ?`, id)
	return scanRun(row)
}

func (s *Store) ListRuns(ctx context.Context, limit int) ([]model.Run, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, status, priority, repetitions, request_json, report_json,
		       last_error_code, last_error_message, created_at, updated_at,
		       prepared_at, started_at, finished_at, canceled_at
		FROM eval_runs
		ORDER BY created_at DESC, id DESC
		LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var runs []model.Run
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

func (s *Store) ListRunsForReconcile(ctx context.Context, limit int) ([]model.Run, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, status, priority, repetitions, request_json, report_json,
		       last_error_code, last_error_message, created_at, updated_at,
		       prepared_at, started_at, finished_at, canceled_at
		FROM eval_runs
		WHERE status IN (?, ?)
		ORDER BY priority DESC, created_at ASC, id ASC
		LIMIT ?`, model.RunSubmitted, model.RunPreparing, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var runs []model.Run
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, rows.Err()
}

func (s *Store) PrepareRun(ctx context.Context, run model.Run, req model.SubmitRunRequest, maxAttempts int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	now := nowText()
	if _, err := tx.ExecContext(ctx, `
		UPDATE eval_runs SET status = ?, updated_at = ? WHERE id = ? AND status IN (?, ?)`,
		model.RunPreparing, now, run.ID, model.RunSubmitted, model.RunPreparing); err != nil {
		return err
	}

	assetIDs := make(map[string]int64, len(req.Samples))
	for _, sample := range req.Samples {
		info, err := os.Stat(sample.AudioPath)
		if err != nil {
			return fmt.Errorf("stat audio path %s: %w", sample.AudioPath, err)
		}
		assetID, err := ensureAudioAsset(ctx, tx, sample.AudioPath, info.Size(), info.ModTime().Unix())
		if err != nil {
			return err
		}
		assetIDs[sample.ID] = assetID
	}

	targetIDs := make(map[string]int64, len(req.Targets))
	for _, target := range req.Targets {
		paramsJSON := normalizeRawJSON(target.Params, `{}`)
		pricingJSON := normalizeRawJSON(target.Pricing, ``)
		res, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO eval_targets(run_id, target_id, provider, model, api_key, params_json, pricing_json, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			run.ID, target.ID, target.Provider, target.Model, target.APIKey, paramsJSON, nullableString(pricingJSON), now)
		if err != nil {
			return err
		}
		id, _ := res.LastInsertId()
		if id == 0 {
			id, err = lookupTargetID(ctx, tx, run.ID, target.ID)
			if err != nil {
				return err
			}
		}
		targetIDs[target.ID] = id
	}

	sampleIDs := make(map[string]int64, len(req.Samples))
	for _, sample := range req.Samples {
		tags, _ := json.Marshal(sample.Tags)
		res, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO samples(run_id, sample_id, audio_path, language, ground_truth, tags_json, audio_asset_id, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			run.ID, sample.ID, sample.AudioPath, sample.Language, sample.GroundTruth, string(tags), assetIDs[sample.ID], now)
		if err != nil {
			return err
		}
		id, _ := res.LastInsertId()
		if id == 0 {
			id, err = lookupSampleID(ctx, tx, run.ID, sample.ID)
			if err != nil {
				return err
			}
		}
		sampleIDs[sample.ID] = id
	}

	for _, sample := range req.Samples {
		for _, target := range req.Targets {
			for repetition := 1; repetition <= req.Repetitions; repetition++ {
				if _, err := tx.ExecContext(ctx, `
					INSERT OR IGNORE INTO tasks(run_id, sample_id, target_id, repetition, status, priority, max_attempts, created_at, updated_at)
					VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
					run.ID, sampleIDs[sample.ID], targetIDs[target.ID], repetition, model.TaskPending, run.Priority, maxAttempts, now, now); err != nil {
					return err
				}
			}
		}
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE eval_runs SET status = ?, prepared_at = COALESCE(prepared_at, ?), updated_at = ?
		WHERE id = ?`, model.RunQueued, now, now, run.ID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) MarkRunFailed(ctx context.Context, runID int64, code, message string) error {
	now := nowText()
	_, err := s.db.ExecContext(ctx, `
		UPDATE eval_runs
		SET status = ?, last_error_code = ?, last_error_message = ?, updated_at = ?, finished_at = COALESCE(finished_at, ?)
		WHERE id = ?`, model.RunFailed, code, message, now, now, runID)
	return err
}

func (s *Store) ClaimTask(ctx context.Context, workerID string, lease time.Duration) (*model.ClaimedTask, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	now := nowText()
	var taskID int64
	err = tx.QueryRowContext(ctx, `
		SELECT id
		FROM tasks
		WHERE status = ?
		  AND attempt_count < max_attempts
		  AND (next_attempt_after IS NULL OR next_attempt_after <= ?)
		ORDER BY priority DESC, created_at ASC, id ASC
		LIMIT 1`, model.TaskPending, now).Scan(&taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	lockedUntil := time.Now().UTC().Add(lease).Format(time.RFC3339Nano)
	res, err := tx.ExecContext(ctx, `
		UPDATE tasks
		SET status = ?, attempt_count = attempt_count + 1, locked_by = ?, locked_until = ?,
		    started_at = COALESCE(started_at, ?), updated_at = ?
		WHERE id = ? AND status = ?`,
		model.TaskRunning, workerID, lockedUntil, now, now, taskID, model.TaskPending)
	if err != nil {
		return nil, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return nil, nil
	}

	var attemptNo int
	if err := tx.QueryRowContext(ctx, `SELECT attempt_count FROM tasks WHERE id = ?`, taskID).Scan(&attemptNo); err != nil {
		return nil, err
	}
	res, err = tx.ExecContext(ctx, `
		INSERT INTO attempts(task_id, attempt_no, status, worker_id, started_at)
		VALUES (?, ?, ?, ?, ?)`,
		taskID, attemptNo, model.AttemptRunning, workerID, now)
	if err != nil {
		return nil, err
	}
	attemptID, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}

	claimed, err := queryClaimedTask(ctx, tx, taskID, attemptID)
	if err != nil {
		return nil, err
	}
	if err := updateRunStatusTx(ctx, tx, claimed.Task.RunID, nil); err != nil {
		return nil, err
	}
	return claimed, tx.Commit()
}

func (s *Store) ExtendTaskLease(ctx context.Context, taskID int64, workerID string, lease time.Duration) error {
	lockedUntil := time.Now().UTC().Add(lease).Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET locked_until = ?, updated_at = ?
		WHERE id = ? AND locked_by = ? AND status = ?`,
		lockedUntil, nowText(), taskID, workerID, model.TaskRunning)
	return err
}

func (s *Store) InsertTranscriptEvent(ctx context.Context, event model.TranscriptEvent) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO transcript_events(attempt_id, seq, provider, provider_event_type, normalized_type, elapsed_ms, text, is_final, raw_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		event.AttemptID, event.Seq, event.Provider, event.ProviderEventType, event.NormalizedType,
		event.ElapsedMS, event.Text, event.IsFinal, event.RawJSON, nowText())
	return err
}

func (s *Store) ListTranscriptEvents(ctx context.Context, runID int64, limit int) ([]TranscriptEventRow, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT te.attempt_id, a.task_id, s.sample_id, et.target_id,
		       te.seq, te.provider, te.provider_event_type, te.normalized_type,
		       te.elapsed_ms, te.text, te.is_final, te.raw_json, te.created_at
		FROM transcript_events te
		JOIN attempts a ON a.id = te.attempt_id
		JOIN tasks t ON t.id = a.task_id
		JOIN samples s ON s.id = t.sample_id
		JOIN eval_targets et ON et.id = t.target_id
		WHERE t.run_id = ?
		ORDER BY te.created_at ASC, te.attempt_id ASC, te.seq ASC
		LIMIT ?`, runID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TranscriptEventRow
	for rows.Next() {
		var row TranscriptEventRow
		var providerEventType, text, rawJSON sql.NullString
		var created string
		if err := rows.Scan(&row.AttemptID, &row.TaskID, &row.SampleID, &row.TargetID,
			&row.Seq, &row.Provider, &providerEventType, &row.NormalizedType,
			&row.ElapsedMS, &text, &row.IsFinal, &rawJSON, &created); err != nil {
			return nil, err
		}
		row.ProviderEventType = nullableStringPtr(providerEventType)
		row.Text = nullableStringPtr(text)
		row.RawJSON = nullableStringPtr(rawJSON)
		row.CreatedAt = mustParseTime(created)
		out = append(out, row)
	}
	return out, rows.Err()
}

func (s *Store) CompleteTaskSuccess(ctx context.Context, taskID, attemptID int64, result model.Result, metrics []model.MetricValue) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := nowText()
	if _, err := tx.ExecContext(ctx, `
		INSERT OR REPLACE INTO results(task_id, attempt_id, transcript, latency_json, cost_json, error_code, error_message, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		taskID, attemptID, result.Transcript, result.LatencyJSON, result.CostJSON, result.ErrorCode, result.ErrorMessage, now); err != nil {
		return err
	}
	for _, metric := range metrics {
		if _, err := tx.ExecContext(ctx, `
			INSERT OR REPLACE INTO metric_values(task_id, metric_name, metric_value, metric_json, created_at)
			VALUES (?, ?, ?, ?, ?)`,
			taskID, metric.Name, metric.Value, metric.MetricJSON, now); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE attempts SET status = ?, finished_at = ?
		WHERE id = ?`, model.AttemptSucceeded, now, attemptID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE tasks
		SET status = ?, locked_by = NULL, locked_until = NULL, updated_at = ?, finished_at = ?
		WHERE id = ?`, model.TaskSucceeded, now, now, taskID); err != nil {
		return err
	}
	runID, err := lookupTaskRunID(ctx, tx, taskID)
	if err != nil {
		return err
	}
	if err := updateRunStatusTx(ctx, tx, runID, nil); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) CompleteTaskFailure(ctx context.Context, taskID, attemptID int64, code, message string, retryable bool, backoff time.Duration) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := nowText()
	if _, err := tx.ExecContext(ctx, `
		UPDATE attempts SET status = ?, finished_at = ?, error_code = ?, error_message = ?, retryable = ?
		WHERE id = ?`, model.AttemptFailed, now, code, message, retryable, attemptID); err != nil {
		return err
	}
	var attemptCount, maxAttempts int
	var runID int64
	if err := tx.QueryRowContext(ctx, `SELECT run_id, attempt_count, max_attempts FROM tasks WHERE id = ?`, taskID).Scan(&runID, &attemptCount, &maxAttempts); err != nil {
		return err
	}
	nextStatus := model.TaskFailed
	var nextAttempt any
	if retryable && attemptCount < maxAttempts {
		nextStatus = model.TaskPending
		nextAttempt = time.Now().UTC().Add(backoff).Format(time.RFC3339Nano)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE tasks
		SET status = ?, next_attempt_after = ?, locked_by = NULL, locked_until = NULL,
		    last_error_code = ?, last_error_message = ?, updated_at = ?,
		    finished_at = CASE WHEN ? = ? THEN ? ELSE finished_at END
		WHERE id = ?`,
		nextStatus, nextAttempt, code, message, now, nextStatus, model.TaskFailed, now, taskID); err != nil {
		return err
	}
	if err := updateRunStatusTx(ctx, tx, runID, nil); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) CancelRun(ctx context.Context, runID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := nowText()
	if _, err := tx.ExecContext(ctx, `
		UPDATE eval_runs SET status = ?, canceled_at = ?, updated_at = ?
		WHERE id = ? AND status NOT IN (?, ?, ?, ?)`,
		model.RunCanceled, now, now, runID, model.RunCompleted, model.RunCompletedWithFailures, model.RunFailed, model.RunCanceled); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE tasks SET status = ?, updated_at = ?, finished_at = ?
		WHERE run_id = ? AND status = ?`,
		model.TaskCanceled, now, now, runID, model.TaskPending); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE tasks SET cancel_requested = 1, updated_at = ?
		WHERE run_id = ? AND status = ?`,
		now, runID, model.TaskRunning); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) Sweep(ctx context.Context, lease time.Duration) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := nowText()
	rows, err := tx.QueryContext(ctx, `
		SELECT id, run_id, attempt_count, max_attempts
		FROM tasks
		WHERE status = ? AND locked_until IS NOT NULL AND locked_until < ?`,
		model.TaskRunning, now)
	if err != nil {
		return err
	}
	type staleTask struct {
		id, runID     int64
		attempts, max int
	}
	var stale []staleTask
	for rows.Next() {
		var st staleTask
		if err := rows.Scan(&st.id, &st.runID, &st.attempts, &st.max); err != nil {
			rows.Close()
			return err
		}
		stale = append(stale, st)
	}
	rows.Close()
	for _, st := range stale {
		status := model.TaskPending
		if st.attempts >= st.max {
			status = model.TaskFailed
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE tasks SET status = ?, locked_by = NULL, locked_until = NULL,
			    last_error_code = ?, last_error_message = ?, updated_at = ?
			WHERE id = ?`, status, "stale_task_lease", "worker lease expired", now, st.id); err != nil {
			return err
		}
		if err := updateRunStatusTx(ctx, tx, st.runID, nil); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE audio_assets
		SET status = ?, locked_by = NULL, locked_until = NULL, updated_at = ?
		WHERE status = ? AND locked_until IS NOT NULL AND locked_until < ?`,
		model.AudioPending, now, model.AudioNormalizing, now); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) RunCounts(ctx context.Context, runID int64) (model.TaskCounts, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT status, COUNT(*) FROM tasks WHERE run_id = ? GROUP BY status`, runID)
	if err != nil {
		return model.TaskCounts{}, err
	}
	defer rows.Close()
	counts := model.TaskCounts{}
	for rows.Next() {
		var status string
		var count int
		if err := rows.Scan(&status, &count); err != nil {
			return model.TaskCounts{}, err
		}
		counts.Total += count
		switch status {
		case model.TaskPending:
			counts.Pending = count
		case model.TaskRunning:
			counts.Running = count
		case model.TaskSucceeded:
			counts.Succeeded = count
		case model.TaskFailed:
			counts.Failed = count
		case model.TaskCanceled:
			counts.Canceled = count
		}
	}
	return counts, rows.Err()
}

func (s *Store) RunStats(ctx context.Context, runID int64) (RunStats, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT
			(SELECT COUNT(*) FROM samples WHERE run_id = ?),
			(SELECT COUNT(*) FROM eval_targets WHERE run_id = ?),
			(SELECT COUNT(aa.duration_ms)
			 FROM samples s
			 JOIN audio_assets aa ON aa.id = s.audio_asset_id
			 WHERE s.run_id = ? AND aa.duration_ms IS NOT NULL),
			(SELECT COALESCE(SUM(aa.duration_ms), 0)
			 FROM samples s
			 JOIN audio_assets aa ON aa.id = s.audio_asset_id
			 WHERE s.run_id = ? AND aa.duration_ms IS NOT NULL)`,
		runID, runID, runID, runID)
	var stats RunStats
	var durationCount int
	var durationSum int64
	if err := row.Scan(&stats.Samples, &stats.Targets, &durationCount, &durationSum); err != nil {
		return RunStats{}, err
	}
	if durationCount > 0 {
		stats.TotalAudioDurationMS = &durationSum
	}
	return stats, nil
}

func (s *Store) ListTasks(ctx context.Context, runID int64) ([]model.Task, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT t.id, t.run_id, t.sample_id, t.target_id, s.sample_id, et.target_id, et.provider,
		       t.repetition, t.status, t.priority, t.attempt_count, t.max_attempts,
		       t.next_attempt_after, t.locked_by, t.locked_until, t.cancel_requested,
		       t.last_error_code, t.last_error_message, t.created_at, t.updated_at,
		       t.started_at, t.finished_at
		FROM tasks t
		JOIN samples s ON s.id = t.sample_id
		JOIN eval_targets et ON et.id = t.target_id
		WHERE t.run_id = ?
		ORDER BY t.id`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tasks []model.Task
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, task)
	}
	return tasks, rows.Err()
}

func (s *Store) ListSucceededTaskResults(ctx context.Context, runID int64) ([]TaskResultRow, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT t.id, s.sample_id, et.target_id, et.provider, t.repetition,
		       s.ground_truth, s.audio_path, s.language, s.tags_json, aa.duration_ms,
		       r.transcript, r.latency_json, r.cost_json,
		       mv1.metric_value, mv2.metric_value, mv3.metric_value
		FROM tasks t
		JOIN samples s ON s.id = t.sample_id
		JOIN eval_targets et ON et.id = t.target_id
		LEFT JOIN audio_assets aa ON aa.id = s.audio_asset_id
		JOIN results r ON r.task_id = t.id
		LEFT JOIN metric_values mv1 ON mv1.task_id = t.id AND mv1.metric_name = 'MER'
		LEFT JOIN metric_values mv2 ON mv2.task_id = t.id AND mv2.metric_name = 'WER'
		LEFT JOIN metric_values mv3 ON mv3.task_id = t.id AND mv3.metric_name = 'CER'
		WHERE t.run_id = ? AND t.status = ?
		ORDER BY et.target_id, s.sample_id, t.repetition`, runID, model.TaskSucceeded)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TaskResultRow
	for rows.Next() {
		var row TaskResultRow
		var mer, wer, cer sql.NullFloat64
		var language, tags sql.NullString
		var duration sql.NullInt64
		if err := rows.Scan(&row.TaskID, &row.SampleID, &row.TargetID, &row.Provider, &row.Repetition,
			&row.GroundTruth, &row.AudioPath, &language, &tags, &duration,
			&row.Transcript, &row.LatencyJSON, &row.CostJSON, &mer, &wer, &cer); err != nil {
			return nil, err
		}
		row.Language = nullableStringPtr(language)
		row.TagsJSON = nullableStringPtr(tags)
		if duration.Valid {
			v := duration.Int64
			row.DurationMS = &v
		}
		row.MER = nullableFloatPtr(mer)
		row.WER = nullableFloatPtr(wer)
		row.CER = nullableFloatPtr(cer)
		out = append(out, row)
	}
	return out, rows.Err()
}

func (s *Store) UpdateRunReport(ctx context.Context, runID int64, reportJSON string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE eval_runs SET report_json = ?, updated_at = ? WHERE id = ?`, reportJSON, nowText(), runID)
	return err
}

func (s *Store) ClaimAudioAsset(ctx context.Context, assetID int64, workerID string, lease time.Duration) (model.AudioAsset, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return model.AudioAsset{}, false, err
	}
	defer tx.Rollback()
	now := nowText()
	lockedUntil := time.Now().UTC().Add(lease).Format(time.RFC3339Nano)
	res, err := tx.ExecContext(ctx, `
		UPDATE audio_assets
		SET status = ?, locked_by = ?, locked_until = ?, updated_at = ?
		WHERE id = ? AND status = ?`,
		model.AudioNormalizing, workerID, lockedUntil, now, assetID, model.AudioPending)
	if err != nil {
		return model.AudioAsset{}, false, err
	}
	affected, _ := res.RowsAffected()
	asset, err := queryAudioAsset(ctx, tx, assetID)
	if err != nil {
		return model.AudioAsset{}, false, err
	}
	return asset, affected > 0, tx.Commit()
}

func (s *Store) MarkAudioAssetReady(ctx context.Context, assetID int64, workerID, sha256 string, durationMS int64, normalizedPath, normalizedFormat string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE audio_assets
		SET status = ?, sha256 = ?, duration_ms = ?, normalized_path = ?, normalized_format = ?,
		    locked_by = NULL, locked_until = NULL, error_code = NULL, error_message = NULL, updated_at = ?
		WHERE id = ? AND locked_by = ?`,
		model.AudioReady, sha256, durationMS, normalizedPath, normalizedFormat, nowText(), assetID, workerID)
	return err
}

func (s *Store) MarkAudioAssetFailed(ctx context.Context, assetID int64, workerID, code, message string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE audio_assets
		SET status = ?, locked_by = NULL, locked_until = NULL, error_code = ?, error_message = ?, updated_at = ?
		WHERE id = ? AND locked_by = ?`,
		model.AudioFailed, code, message, nowText(), assetID, workerID)
	return err
}

func (s *Store) GetAudioAsset(ctx context.Context, assetID int64) (model.AudioAsset, error) {
	return queryAudioAsset(ctx, s.db, assetID)
}

func (s *Store) RecomputeRunStatus(ctx context.Context, runID int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := updateRunStatusTx(ctx, tx, runID, nil); err != nil {
		return err
	}
	return tx.Commit()
}

type TaskResultRow struct {
	TaskID      int64          `json:"task_id"`
	SampleID    string         `json:"sample_id"`
	TargetID    string         `json:"target_id"`
	Provider    string         `json:"provider"`
	Repetition  int            `json:"repetition"`
	GroundTruth string         `json:"ground_truth"`
	AudioPath   string         `json:"audio_path"`
	Language    *string        `json:"language,omitempty"`
	TagsJSON    *string        `json:"-"`
	DurationMS  *int64         `json:"duration_ms,omitempty"`
	Transcript  string         `json:"transcript"`
	LatencyJSON string         `json:"latency_json"`
	CostJSON    sql.NullString `json:"-"`
	MER         *float64       `json:"mer,omitempty"`
	WER         *float64       `json:"wer,omitempty"`
	CER         *float64       `json:"cer,omitempty"`
}

type RunStats struct {
	Samples              int    `json:"samples"`
	Targets              int    `json:"targets"`
	TotalAudioDurationMS *int64 `json:"total_audio_duration_ms,omitempty"`
}

type TranscriptEventRow struct {
	AttemptID         int64     `json:"attempt_id"`
	TaskID            int64     `json:"task_id"`
	SampleID          string    `json:"sample_id"`
	TargetID          string    `json:"target_id"`
	Seq               int       `json:"seq"`
	Provider          string    `json:"provider"`
	ProviderEventType *string   `json:"provider_event_type,omitempty"`
	NormalizedType    string    `json:"normalized_type"`
	ElapsedMS         int64     `json:"elapsed_ms"`
	Text              *string   `json:"text,omitempty"`
	IsFinal           bool      `json:"is_final"`
	RawJSON           *string   `json:"raw_json,omitempty"`
	CreatedAt         time.Time `json:"created_at"`
}

type rowScanner interface {
	Scan(dest ...any) error
}

type rowQueryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func queryAudioAsset(ctx context.Context, q rowQueryer, assetID int64) (model.AudioAsset, error) {
	row := q.QueryRowContext(ctx, `
		SELECT id, original_path, file_size, mtime_unix, sha256, duration_ms, normalized_path,
		       normalized_format, status, locked_by, locked_until, error_code, error_message, created_at, updated_at
		FROM audio_assets WHERE id = ?`, assetID)
	var asset model.AudioAsset
	var sha, normalizedPath, normalizedFormat sql.NullString
	var duration sql.NullInt64
	var lockedBy, lockedUntil, errCode, errMessage sql.NullString
	var created, updated string
	if err := row.Scan(&asset.ID, &asset.OriginalPath, &asset.FileSize, &asset.MtimeUnix, &sha, &duration,
		&normalizedPath, &normalizedFormat, &asset.Status, &lockedBy, &lockedUntil, &errCode, &errMessage,
		&created, &updated); err != nil {
		return model.AudioAsset{}, err
	}
	asset.SHA256 = nullableStringPtr(sha)
	if duration.Valid {
		v := duration.Int64
		asset.DurationMS = &v
	}
	asset.NormalizedPath = nullableStringPtr(normalizedPath)
	asset.NormalizedFormat = nullableStringPtr(normalizedFormat)
	asset.LockedBy = nullableStringPtr(lockedBy)
	asset.LockedUntil = nullableTimePtr(lockedUntil)
	asset.ErrorCode = nullableStringPtr(errCode)
	asset.ErrorMessage = nullableStringPtr(errMessage)
	asset.CreatedAt = mustParseTime(created)
	asset.UpdatedAt = mustParseTime(updated)
	return asset, nil
}

func scanRun(row rowScanner) (model.Run, error) {
	var run model.Run
	var report, lastCode, lastMessage sql.NullString
	var created, updated string
	var prepared, started, finished, canceled sql.NullString
	if err := row.Scan(&run.ID, &run.Status, &run.Priority, &run.Repetitions, &run.RequestJSON, &report,
		&lastCode, &lastMessage, &created, &updated, &prepared, &started, &finished, &canceled); err != nil {
		return model.Run{}, err
	}
	run.ReportJSON = nullableStringPtr(report)
	run.LastErrorCode = nullableStringPtr(lastCode)
	run.LastErrorMessage = nullableStringPtr(lastMessage)
	run.CreatedAt = mustParseTime(created)
	run.UpdatedAt = mustParseTime(updated)
	run.PreparedAt = nullableTimePtr(prepared)
	run.StartedAt = nullableTimePtr(started)
	run.FinishedAt = nullableTimePtr(finished)
	run.CanceledAt = nullableTimePtr(canceled)
	return run, nil
}

func scanTask(row rowScanner) (model.Task, error) {
	var task model.Task
	var next, lockedUntil, created, updated, started, finished sql.NullString
	var lockedBy, lastCode, lastMessage sql.NullString
	if err := row.Scan(&task.ID, &task.RunID, &task.SampleRowID, &task.TargetRowID, &task.SampleID, &task.TargetID, &task.Provider,
		&task.Repetition, &task.Status, &task.Priority, &task.AttemptCount, &task.MaxAttempts,
		&next, &lockedBy, &lockedUntil, &task.CancelRequested, &lastCode, &lastMessage,
		&created, &updated, &started, &finished); err != nil {
		return model.Task{}, err
	}
	task.NextAttemptAfter = nullableTimePtr(next)
	task.LockedBy = nullableStringPtr(lockedBy)
	task.LockedUntil = nullableTimePtr(lockedUntil)
	task.LastErrorCode = nullableStringPtr(lastCode)
	task.LastErrorMessage = nullableStringPtr(lastMessage)
	task.CreatedAt = mustParseTime(created.String)
	task.UpdatedAt = mustParseTime(updated.String)
	task.StartedAt = nullableTimePtr(started)
	task.FinishedAt = nullableTimePtr(finished)
	return task, nil
}

func queryClaimedTask(ctx context.Context, tx *sql.Tx, taskID, attemptID int64) (*model.ClaimedTask, error) {
	row := tx.QueryRowContext(ctx, `
		SELECT
			t.id, t.run_id, t.sample_id, t.target_id, s.sample_id, et.target_id, et.provider,
			t.repetition, t.status, t.priority, t.attempt_count, t.max_attempts,
			t.next_attempt_after, t.locked_by, t.locked_until, t.cancel_requested,
			t.last_error_code, t.last_error_message, t.created_at, t.updated_at,
			t.started_at, t.finished_at,
			a.id, a.task_id, a.attempt_no, a.status, a.worker_id, a.started_at,
			a.finished_at, a.error_code, a.error_message, a.retryable,
			s.id, s.run_id, s.sample_id, s.audio_path, s.language, s.ground_truth, s.tags_json, s.audio_asset_id, s.created_at,
			et.id, et.run_id, et.target_id, et.provider, et.model, et.api_key, et.params_json, et.pricing_json, et.created_at,
			aa.id, aa.original_path, aa.file_size, aa.mtime_unix, aa.sha256, aa.duration_ms, aa.normalized_path,
			aa.normalized_format, aa.status, aa.locked_by, aa.locked_until, aa.error_code, aa.error_message, aa.created_at, aa.updated_at
		FROM tasks t
		JOIN attempts a ON a.id = ?
		JOIN samples s ON s.id = t.sample_id
		JOIN eval_targets et ON et.id = t.target_id
		JOIN audio_assets aa ON aa.id = s.audio_asset_id
		WHERE t.id = ?`, attemptID, taskID)

	var c model.ClaimedTask
	var taskCreated, taskUpdated, taskStarted, taskFinished sql.NullString
	var taskNext, taskLockedUntil sql.NullString
	var taskLockedBy, taskLastCode, taskLastMessage sql.NullString
	var attemptStarted string
	var attemptFinished, attemptErrCode, attemptErrMessage sql.NullString
	var attemptRetryable sql.NullBool
	var sampleTags sql.NullString
	var sampleCreated string
	var targetPricing sql.NullString
	var targetCreated string
	var assetSHA, assetNormalizedPath, assetNormalizedFormat sql.NullString
	var assetDuration sql.NullInt64
	var assetLockedBy, assetLockedUntil, assetErrCode, assetErrMessage sql.NullString
	var assetCreated, assetUpdated string
	if err := row.Scan(
		&c.Task.ID, &c.Task.RunID, &c.Task.SampleRowID, &c.Task.TargetRowID, &c.Task.SampleID, &c.Task.TargetID, &c.Task.Provider,
		&c.Task.Repetition, &c.Task.Status, &c.Task.Priority, &c.Task.AttemptCount, &c.Task.MaxAttempts,
		&taskNext, &taskLockedBy, &taskLockedUntil, &c.Task.CancelRequested, &taskLastCode, &taskLastMessage,
		&taskCreated, &taskUpdated, &taskStarted, &taskFinished,
		&c.Attempt.ID, &c.Attempt.TaskID, &c.Attempt.AttemptNo, &c.Attempt.Status, &c.Attempt.WorkerID, &attemptStarted,
		&attemptFinished, &attemptErrCode, &attemptErrMessage, &attemptRetryable,
		&c.Sample.ID, &c.Sample.RunID, &c.Sample.SampleID, &c.Sample.AudioPath, &c.Sample.Language, &c.Sample.GroundTruth, &sampleTags, &c.Sample.AudioAssetID, &sampleCreated,
		&c.Target.ID, &c.Target.RunID, &c.Target.TargetID, &c.Target.Provider, &c.Target.Model, &c.Target.APIKey, &c.Target.ParamsJSON, &targetPricing, &targetCreated,
		&c.Asset.ID, &c.Asset.OriginalPath, &c.Asset.FileSize, &c.Asset.MtimeUnix, &assetSHA, &assetDuration, &assetNormalizedPath,
		&assetNormalizedFormat, &c.Asset.Status, &assetLockedBy, &assetLockedUntil, &assetErrCode, &assetErrMessage, &assetCreated, &assetUpdated); err != nil {
		return nil, err
	}
	c.Task.NextAttemptAfter = nullableTimePtr(taskNext)
	c.Task.LockedBy = nullableStringPtr(taskLockedBy)
	c.Task.LockedUntil = nullableTimePtr(taskLockedUntil)
	c.Task.LastErrorCode = nullableStringPtr(taskLastCode)
	c.Task.LastErrorMessage = nullableStringPtr(taskLastMessage)
	c.Task.CreatedAt = mustParseTime(taskCreated.String)
	c.Task.UpdatedAt = mustParseTime(taskUpdated.String)
	c.Task.StartedAt = nullableTimePtr(taskStarted)
	c.Task.FinishedAt = nullableTimePtr(taskFinished)
	c.Attempt.StartedAt = mustParseTime(attemptStarted)
	c.Attempt.FinishedAt = nullableTimePtr(attemptFinished)
	c.Attempt.ErrorCode = nullableStringPtr(attemptErrCode)
	c.Attempt.ErrorMessage = nullableStringPtr(attemptErrMessage)
	if attemptRetryable.Valid {
		v := attemptRetryable.Bool
		c.Attempt.Retryable = &v
	}
	c.Sample.TagsJSON = nullableStringPtr(sampleTags)
	c.Sample.CreatedAt = mustParseTime(sampleCreated)
	c.Target.PricingJSON = nullableStringPtr(targetPricing)
	c.Target.CreatedAt = mustParseTime(targetCreated)
	c.Asset.SHA256 = nullableStringPtr(assetSHA)
	if assetDuration.Valid {
		duration := assetDuration.Int64
		c.Asset.DurationMS = &duration
	}
	c.Asset.NormalizedPath = nullableStringPtr(assetNormalizedPath)
	c.Asset.NormalizedFormat = nullableStringPtr(assetNormalizedFormat)
	c.Asset.LockedBy = nullableStringPtr(assetLockedBy)
	c.Asset.LockedUntil = nullableTimePtr(assetLockedUntil)
	c.Asset.ErrorCode = nullableStringPtr(assetErrCode)
	c.Asset.ErrorMessage = nullableStringPtr(assetErrMessage)
	c.Asset.CreatedAt = mustParseTime(assetCreated)
	c.Asset.UpdatedAt = mustParseTime(assetUpdated)
	return &c, nil
}

func updateRunStatusTx(ctx context.Context, tx *sql.Tx, runID int64, forced *string) error {
	if forced != nil {
		_, err := tx.ExecContext(ctx, `UPDATE eval_runs SET status = ?, updated_at = ? WHERE id = ?`, *forced, nowText(), runID)
		return err
	}
	var status string
	if err := tx.QueryRowContext(ctx, `SELECT status FROM eval_runs WHERE id = ?`, runID).Scan(&status); err != nil {
		return err
	}
	if model.TerminalRunStatus(status) && status != model.RunCompleted && status != model.RunCompletedWithFailures {
		return nil
	}
	var total, pending, running, succeeded, failed, canceled int
	rows, err := tx.QueryContext(ctx, `SELECT status, COUNT(*) FROM tasks WHERE run_id = ? GROUP BY status`, runID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var st string
		var count int
		if err := rows.Scan(&st, &count); err != nil {
			rows.Close()
			return err
		}
		total += count
		switch st {
		case model.TaskPending:
			pending = count
		case model.TaskRunning:
			running = count
		case model.TaskSucceeded:
			succeeded = count
		case model.TaskFailed:
			failed = count
		case model.TaskCanceled:
			canceled = count
		}
	}
	rows.Close()
	next := status
	now := nowText()
	var finished any
	if total == 0 {
		return nil
	}
	switch {
	case running > 0:
		next = model.RunRunning
	case pending > 0:
		if succeeded > 0 || failed > 0 || canceled > 0 {
			next = model.RunRunning
		} else {
			next = model.RunQueued
		}
	case succeeded == total:
		next = model.RunCompleted
		finished = now
	case succeeded > 0 && succeeded+failed+canceled == total:
		next = model.RunCompletedWithFailures
		finished = now
	case failed+canceled == total:
		next = model.RunFailed
		finished = now
	}
	_, err = tx.ExecContext(ctx, `
		UPDATE eval_runs
		SET status = ?, updated_at = ?, started_at = CASE WHEN ? = ? AND started_at IS NULL THEN ? ELSE started_at END,
		    finished_at = COALESCE(?, finished_at)
		WHERE id = ?`, next, now, next, model.RunRunning, now, finished, runID)
	return err
}

func ensureAudioAsset(ctx context.Context, tx *sql.Tx, path string, size, mtime int64) (int64, error) {
	now := nowText()
	res, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO audio_assets(original_path, file_size, mtime_unix, status, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)`, path, size, mtime, model.AudioPending, now, now)
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	if id != 0 {
		return id, nil
	}
	if err := tx.QueryRowContext(ctx, `
		SELECT id FROM audio_assets WHERE original_path = ? AND file_size = ? AND mtime_unix = ?`,
		path, size, mtime).Scan(&id); err != nil {
		return 0, err
	}
	return id, nil
}

func lookupTargetID(ctx context.Context, tx *sql.Tx, runID int64, targetID string) (int64, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM eval_targets WHERE run_id = ? AND target_id = ?`, runID, targetID).Scan(&id)
	return id, err
}

func lookupSampleID(ctx context.Context, tx *sql.Tx, runID int64, sampleID string) (int64, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM samples WHERE run_id = ? AND sample_id = ?`, runID, sampleID).Scan(&id)
	return id, err
}

func lookupTaskRunID(ctx context.Context, tx *sql.Tx, taskID int64) (int64, error) {
	var runID int64
	err := tx.QueryRowContext(ctx, `SELECT run_id FROM tasks WHERE id = ?`, taskID).Scan(&runID)
	return runID, err
}

func normalizeRawJSON(raw json.RawMessage, def string) string {
	if len(raw) == 0 {
		return def
	}
	return string(raw)
}

func nullableString(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func nullableStringPtr(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	return &v.String
}

func nullableFloatPtr(v sql.NullFloat64) *float64 {
	if !v.Valid {
		return nil
	}
	return &v.Float64
}

func nullableTimePtr(v sql.NullString) *time.Time {
	if !v.Valid || v.String == "" {
		return nil
	}
	t := mustParseTime(v.String)
	return &t
}

func mustParseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err == nil {
		return t
	}
	t, err = time.Parse("2006-01-02 15:04:05", s)
	if err == nil {
		return t.UTC()
	}
	return time.Time{}
}

func nowText() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

const schema = `
CREATE TABLE IF NOT EXISTS eval_runs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  status TEXT NOT NULL,
  priority INTEGER NOT NULL DEFAULT 0,
  repetitions INTEGER NOT NULL DEFAULT 1,
  request_json TEXT NOT NULL,
  report_json TEXT,
  last_error_code TEXT,
  last_error_message TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  prepared_at TEXT,
  started_at TEXT,
  finished_at TEXT,
  canceled_at TEXT
);
CREATE INDEX IF NOT EXISTS idx_eval_runs_status_priority
  ON eval_runs(status, priority DESC, created_at ASC);

CREATE TABLE IF NOT EXISTS eval_targets (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id INTEGER NOT NULL,
  target_id TEXT NOT NULL,
  provider TEXT NOT NULL,
  model TEXT NOT NULL,
  api_key TEXT NOT NULL,
  params_json TEXT NOT NULL,
  pricing_json TEXT,
  created_at TEXT NOT NULL,
  UNIQUE(run_id, target_id),
  FOREIGN KEY(run_id) REFERENCES eval_runs(id)
);

CREATE TABLE IF NOT EXISTS audio_assets (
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
  locked_until TEXT,
  error_code TEXT,
  error_message TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  UNIQUE(original_path, file_size, mtime_unix)
);

CREATE TABLE IF NOT EXISTS samples (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id INTEGER NOT NULL,
  sample_id TEXT NOT NULL,
  audio_path TEXT NOT NULL,
  language TEXT,
  ground_truth TEXT NOT NULL,
  tags_json TEXT,
  audio_asset_id INTEGER,
  created_at TEXT NOT NULL,
  UNIQUE(run_id, sample_id),
  FOREIGN KEY(run_id) REFERENCES eval_runs(id),
  FOREIGN KEY(audio_asset_id) REFERENCES audio_assets(id)
);

CREATE TABLE IF NOT EXISTS tasks (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  run_id INTEGER NOT NULL,
  sample_id INTEGER NOT NULL,
  target_id INTEGER NOT NULL,
  repetition INTEGER NOT NULL,
  status TEXT NOT NULL,
  priority INTEGER NOT NULL DEFAULT 0,
  attempt_count INTEGER NOT NULL DEFAULT 0,
  max_attempts INTEGER NOT NULL,
  next_attempt_after TEXT,
  locked_by TEXT,
  locked_until TEXT,
  cancel_requested BOOLEAN NOT NULL DEFAULT 0,
  last_error_code TEXT,
  last_error_message TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  started_at TEXT,
  finished_at TEXT,
  UNIQUE(run_id, sample_id, target_id, repetition),
  FOREIGN KEY(run_id) REFERENCES eval_runs(id),
  FOREIGN KEY(sample_id) REFERENCES samples(id),
  FOREIGN KEY(target_id) REFERENCES eval_targets(id)
);
CREATE INDEX IF NOT EXISTS idx_tasks_claim
  ON tasks(status, priority DESC, next_attempt_after, created_at, id);
CREATE INDEX IF NOT EXISTS idx_tasks_run_status
  ON tasks(run_id, status);

CREATE TABLE IF NOT EXISTS attempts (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  task_id INTEGER NOT NULL,
  attempt_no INTEGER NOT NULL,
  status TEXT NOT NULL,
  worker_id TEXT NOT NULL,
  started_at TEXT NOT NULL,
  finished_at TEXT,
  error_code TEXT,
  error_message TEXT,
  retryable BOOLEAN,
  FOREIGN KEY(task_id) REFERENCES tasks(id)
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_attempts_task_no
  ON attempts(task_id, attempt_no);

CREATE TABLE IF NOT EXISTS transcript_events (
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
  created_at TEXT NOT NULL,
  FOREIGN KEY(attempt_id) REFERENCES attempts(id)
);
CREATE INDEX IF NOT EXISTS idx_transcript_events_attempt_seq
  ON transcript_events(attempt_id, seq);

CREATE TABLE IF NOT EXISTS results (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  task_id INTEGER NOT NULL UNIQUE,
  attempt_id INTEGER NOT NULL,
  transcript TEXT NOT NULL,
  latency_json TEXT NOT NULL,
  cost_json TEXT,
  error_code TEXT,
  error_message TEXT,
  created_at TEXT NOT NULL,
  FOREIGN KEY(task_id) REFERENCES tasks(id),
  FOREIGN KEY(attempt_id) REFERENCES attempts(id)
);

CREATE TABLE IF NOT EXISTS metric_values (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  task_id INTEGER NOT NULL,
  metric_name TEXT NOT NULL,
  metric_value REAL,
  metric_json TEXT,
  created_at TEXT NOT NULL,
  UNIQUE(task_id, metric_name),
  FOREIGN KEY(task_id) REFERENCES tasks(id)
);`

func joinErrors(parts ...string) string {
	var clean []string
	for _, part := range parts {
		if strings.TrimSpace(part) != "" {
			clean = append(clean, part)
		}
	}
	return strings.Join(clean, ": ")
}
