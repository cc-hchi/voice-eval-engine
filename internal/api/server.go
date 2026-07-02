package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"voice-eval-engine/internal/db"
	"voice-eval-engine/internal/model"
	"voice-eval-engine/internal/report"
)

type Server struct {
	store  *db.Store
	report *report.Service
}

func NewServer(store *db.Store, reportSvc *report.Service) *Server {
	return &Server{store: store, report: reportSvc}
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/runs", s.handleRuns)
	mux.HandleFunc("/api/v1/runs/", s.handleRunByID)
	return mux
}

func (s *Server) handleRuns(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		s.listRuns(w, r)
		return
	}
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 10<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	var req model.SubmitRunRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if err := validateSubmit(req); err != nil {
		writeError(w, http.StatusBadRequest, err.Code, err.Message)
		return
	}
	if req.Repetitions == 0 {
		req.Repetitions = 1
		body, _ = json.Marshal(req)
	}
	id, err := s.store.InsertRun(r.Context(), string(body), req.Priority, req.Repetitions)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"run_id": id, "status": model.RunSubmitted})
}

func (s *Server) listRuns(w http.ResponseWriter, r *http.Request) {
	limit := parseLimit(r, 50, 200)
	runs, err := s.store.ListRuns(r.Context(), limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	type runSummary struct {
		Run    model.Run        `json:"run"`
		Counts model.TaskCounts `json:"tasks"`
		Stats  db.RunStats      `json:"stats"`
	}
	out := make([]runSummary, 0, len(runs))
	for _, run := range runs {
		counts, _ := s.store.RunCounts(r.Context(), run.ID)
		stats, _ := s.store.RunStats(r.Context(), run.ID)
		out = append(out, runSummary{Run: run, Counts: counts, Stats: stats})
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": out})
}

func (s *Server) handleRunByID(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/runs/")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeError(w, http.StatusNotFound, "not_found", "run not found")
		return
	}
	runID, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_run_id", "invalid run id")
		return
	}
	if len(parts) == 1 && r.Method == http.MethodGet {
		s.getRun(w, r, runID)
		return
	}
	if len(parts) == 2 {
		switch parts[1] {
		case "tasks":
			if r.Method == http.MethodGet {
				s.getTasks(w, r, runID)
				return
			}
		case "report":
			if r.Method == http.MethodGet {
				s.getReport(w, r, runID)
				return
			}
		case "events":
			if r.Method == http.MethodGet {
				s.getEvents(w, r, runID)
				return
			}
		case "cancel":
			if r.Method == http.MethodPost {
				s.cancelRun(w, r, runID)
				return
			}
		}
	}
	writeError(w, http.StatusNotFound, "not_found", "not found")
}

func (s *Server) getRun(w http.ResponseWriter, r *http.Request, runID int64) {
	run, err := s.store.GetRun(r.Context(), runID)
	if err != nil {
		writeError(w, http.StatusNotFound, "not_found", "run not found")
		return
	}
	counts, _ := s.store.RunCounts(r.Context(), runID)
	stats, _ := s.store.RunStats(r.Context(), runID)
	writeJSON(w, http.StatusOK, map[string]any{"run": run, "tasks": counts, "stats": stats})
}

func (s *Server) getTasks(w http.ResponseWriter, r *http.Request, runID int64) {
	tasks, err := s.store.ListTasks(r.Context(), runID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": tasks})
}

func (s *Server) getReport(w http.ResponseWriter, r *http.Request, runID int64) {
	rep, err := s.report.Build(r.Context(), runID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) getEvents(w http.ResponseWriter, r *http.Request, runID int64) {
	limit := parseLimit(r, 500, 5000)
	events, err := s.store.ListTranscriptEvents(r.Context(), runID, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

func (s *Server) cancelRun(w http.ResponseWriter, r *http.Request, runID int64) {
	if err := s.store.CancelRun(r.Context(), runID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"run_id": runID, "status": model.RunCanceled})
}

var idPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`)

func validateSubmit(req model.SubmitRunRequest) *model.APIError {
	if req.Repetitions < 0 {
		return &model.APIError{Code: "invalid_request", Message: "repetitions must be positive"}
	}
	if len(req.Targets) == 0 {
		return &model.APIError{Code: "invalid_request", Message: "targets must be non-empty"}
	}
	if len(req.Samples) == 0 {
		return &model.APIError{Code: "invalid_request", Message: "samples must be non-empty"}
	}
	targetIDs := map[string]bool{}
	for i, target := range req.Targets {
		if !idPattern.MatchString(target.ID) {
			return &model.APIError{Code: "invalid_request", Message: fmt.Sprintf("targets[%d].id is invalid", i)}
		}
		if targetIDs[target.ID] {
			return &model.APIError{Code: "invalid_request", Message: fmt.Sprintf("duplicate target id %q", target.ID)}
		}
		targetIDs[target.ID] = true
		if target.Provider != "openai" && target.Provider != "deepgram" {
			return &model.APIError{Code: "invalid_request", Message: "provider must be openai or deepgram"}
		}
		if strings.TrimSpace(target.Model) == "" {
			return &model.APIError{Code: "invalid_request", Message: fmt.Sprintf("targets[%d].model is required", i)}
		}
		if strings.TrimSpace(target.APIKey) == "" {
			return &model.APIError{Code: "invalid_request", Message: fmt.Sprintf("targets[%d].api_key is required", i)}
		}
	}
	sampleIDs := map[string]bool{}
	for i, sample := range req.Samples {
		if !idPattern.MatchString(sample.ID) {
			return &model.APIError{Code: "invalid_request", Message: fmt.Sprintf("samples[%d].id is invalid", i)}
		}
		if sampleIDs[sample.ID] {
			return &model.APIError{Code: "invalid_request", Message: fmt.Sprintf("duplicate sample id %q", sample.ID)}
		}
		sampleIDs[sample.ID] = true
		if !filepath.IsAbs(sample.AudioPath) {
			return &model.APIError{Code: "invalid_request", Message: fmt.Sprintf("samples[%d].audio_path must be absolute", i)}
		}
		info, err := os.Stat(sample.AudioPath)
		if err != nil {
			return &model.APIError{Code: "invalid_request", Message: fmt.Sprintf("samples[%d].audio_path does not exist", i)}
		}
		if info.IsDir() {
			return &model.APIError{Code: "invalid_request", Message: fmt.Sprintf("samples[%d].audio_path is a directory", i)}
		}
		if strings.TrimSpace(sample.GroundTruth) == "" {
			return &model.APIError{Code: "invalid_request", Message: fmt.Sprintf("samples[%d].ground_truth is required", i)}
		}
	}
	return nil
}

func parseLimit(r *http.Request, fallback, max int) int {
	limit := fallback
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	if limit > max {
		return max
	}
	return limit
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "error": nil})
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"data": nil,
		"error": model.APIError{
			Code:    code,
			Message: message,
		},
	})
}
