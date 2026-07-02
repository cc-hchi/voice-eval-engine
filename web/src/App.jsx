import { useEffect, useMemo, useState } from "react";
import {
  Activity,
  AudioWaveform,
  BarChart3,
  BookOpen,
  CheckCircle2,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  CircleAlert,
  ClipboardList,
  Columns3,
  Copy,
  Download,
  FileAudio,
  FileText,
  Filter,
  Gauge,
  Home,
  ListChecks,
  Loader2,
  MoreVertical,
  Pause,
  Play,
  Plus,
  RefreshCw,
  Search,
  Settings,
  SlidersHorizontal,
  Trophy,
  Upload,
  X,
  XCircle,
} from "lucide-react";

const emptyCounts = { total: 0, pending: 0, running: 0, succeeded: 0, failed: 0, canceled: 0 };

const blankTarget = () => ({
  id: "",
  provider: "openai",
  model: "",
  api_key: "",
  params: "{}",
  pricing: "{}",
});

const blankSample = () => ({
  id: "",
  audio_path: "",
  language: "",
  ground_truth: "",
  tags: "",
});

const defaultForm = {
  priority: 0,
  repetitions: 1,
  targets: [blankTarget()],
  samples: [blankSample()],
};

const navItems = [
  { key: "overview", label: "Overview", icon: Home },
  { key: "tasks", label: "Tasks", icon: ClipboardList },
  { key: "transcripts", label: "Transcripts", icon: FileText },
  { key: "metrics", label: "Metrics", icon: BarChart3 },
  { key: "raw", label: "Raw Events", icon: ListChecks },
  { key: "runs", label: "Runs", icon: Gauge },
];

const metricRows = [
  { key: "wer", label: "WER (%)", suffix: "%", lower: true },
  { key: "cer", label: "CER (%)", suffix: "%", lower: true },
  { key: "rtf", label: "RTF (x)", suffix: "", lower: true },
  { key: "latency", label: "Median Latency (ms)", suffix: "", lower: true },
  { key: "p95", label: "Latency p95 (ms)", suffix: "", lower: true },
  { key: "cost", label: "Cost / Min (USD)", suffix: "", lower: true },
];

const statusLabel = {
  submitted: "Submitted",
  preparing: "Preparing",
  queued: "Queued",
  completed: "Completed",
  completed_with_failures: "Completed with failures",
  running: "Running",
  pending: "Pending",
  succeeded: "Succeeded",
  failed: "Failed",
  canceled: "Canceled",
};

function formatMetric(value, key) {
  if (value === undefined || value === null) return "-";
  if (key === "cost") return `$${value.toFixed(4)}`;
  if (key === "rtf") return value.toFixed(2);
  if (key === "latency" || key === "p95") return `${Math.round(value)}`;
  return `${value.toFixed(2)}%`;
}

function formatDate(value) {
  return value ? new Date(value).toLocaleString() : "-";
}

function formatDurationMS(ms) {
  if (ms === undefined || ms === null) return "-";
  const seconds = Math.round(ms / 1000);
  const minutes = Math.floor(seconds / 60);
  if (minutes === 0) return `${seconds}s`;
  return `${minutes}m ${String(seconds % 60).padStart(2, "0")}s`;
}

function formatElapsedMS(ms) {
  if (ms === undefined || ms === null) return "-";
  if (ms < 1000) return `${ms}ms`;
  return `${(ms / 1000).toFixed(2)}s`;
}

function providerDot(provider) {
  return provider === "OpenAI" ? "provider-openai" : "provider-deepgram";
}

function titleProvider(provider) {
  if (!provider) return "OpenAI";
  return provider.toLowerCase() === "deepgram" ? "Deepgram" : "OpenAI";
}

function pct(value) {
  return typeof value === "number" ? value * 100 : undefined;
}

function mapApiRun(apiRun, counts = emptyCounts, stats = {}) {
  return {
    id: `run_${apiRun.id}`,
    apiID: apiRun.id,
    status: apiRun.status,
    started: formatDate(apiRun.started_at || apiRun.created_at),
    completed: apiRun.finished_at ? formatDate(apiRun.finished_at) : formatDate(apiRun.updated_at),
    duration: apiRun.finished_at && apiRun.started_at ? durationLabel(apiRun.started_at, apiRun.finished_at) : "-",
    samples: stats.samples ?? 0,
    targets: stats.targets ?? 0,
    totalAudio: formatDurationMS(stats.total_audio_duration_ms),
    counts: {
      total: counts?.total ?? 0,
      pending: counts?.pending ?? 0,
      running: counts?.running ?? 0,
      succeeded: counts?.succeeded ?? 0,
      failed: counts?.failed ?? 0,
      canceled: counts?.canceled ?? 0,
    },
  };
}

function mapApiRunSummary(summary) {
  return mapApiRun(summary.run, summary.tasks, summary.stats);
}

function durationLabel(startedAt, finishedAt) {
  const diff = Math.max(0, new Date(finishedAt).getTime() - new Date(startedAt).getTime());
  const seconds = Math.round(diff / 1000);
  const minutes = Math.floor(seconds / 60);
  return `${minutes}m ${String(seconds % 60).padStart(2, "0")}s`;
}

function basename(path) {
  if (!path) return "-";
  const parts = path.split(/[\\/]/);
  return parts[parts.length - 1] || path;
}

function targetsFromReport(report) {
  if (!report?.leaderboard?.length) return [];
  return report.leaderboard.map((row) => {
    const latency = row.p50_ttft_ms ?? row.p50TTFTMS ?? null;
    return {
      id: row.target_id,
      label: row.target_id,
      provider: titleProvider(row.provider),
      model: row.target_id,
      status: report.run_status === "completed_with_failures" ? "completed" : report.run_status,
      samples: row.tasks ?? 0,
      metrics: {
        wer: pct(row.mean_wer) ?? null,
        cer: pct(row.mean_cer) ?? null,
        rtf: null,
        latency,
        p95: null,
        cost: row.mean_cost_usd ?? null,
      },
    };
  });
}

function samplesFromReport(report, targets) {
  if (!report?.results?.length) return [];
  const bySample = new Map();
  report.results.forEach((result) => {
    if (!bySample.has(result.sample_id)) {
      const tags = Array.isArray(result.tags) ? result.tags : [];
      bySample.set(result.sample_id, {
        id: result.sample_id,
        audio: basename(result.audio_path),
        duration: formatDurationMS(result.duration_ms),
        tag: tags[0] || "-",
        tags,
        groundTruth: result.ground_truth,
        transcripts: {},
        metrics: {},
      });
    }
    bySample.get(result.sample_id).metrics[result.target_id] = pct(result.wer) ?? null;
    bySample.get(result.sample_id).transcripts[result.target_id] = result.transcript || "";
  });
  return [...bySample.values()].map((sample) => {
    const metrics = { ...sample.metrics };
    const transcripts = { ...sample.transcripts };
    targets.forEach((target) => {
      if (metrics[target.id] === undefined) metrics[target.id] = null;
      if (transcripts[target.id] === undefined) transcripts[target.id] = "";
    });
    return { ...sample, metrics, transcripts };
  });
}

function tasksFromApi(tasks) {
  if (!tasks?.length) return [];
  return tasks.map((task) => ({
    id: task.id,
    sample: task.sample_id || "-",
    target: task.target_id || "-",
    provider: titleProvider(task.provider),
    status: task.status,
    attempt: `${task.attempt_count}/${task.max_attempts}`,
    latency: null,
    error: task.last_error_message || "",
  }));
}

function bestTargetForSample(sample, targets) {
  return targets.reduce((best, target) => {
    const value = sample.metrics[target.id] ?? Number.POSITIVE_INFINITY;
    const bestValue = best ? sample.metrics[best.id] : Number.POSITIVE_INFINITY;
    return value < bestValue ? target : best;
  }, null);
}

function StatusBadge({ status }) {
  return <span className={`status-badge status-${status}`}>{statusLabel[status] || status}</span>;
}

function MetricBar({ value, max, tone = "blue" }) {
  const width = value === null || value === undefined || !max ? 0 : Math.max(3, Math.min(100, (value / max) * 100));
  return (
    <div className={`metric-bar spark-${tone}`} aria-label="metric value">
      <span style={{ width: `${width}%` }} />
    </div>
  );
}

function IconButton({ children, label, className = "", ...props }) {
  return (
    <button className={`icon-button ${className}`} aria-label={label} title={label} {...props}>
      {children}
    </button>
  );
}

function EmptyState({ title, body }) {
  return (
    <div className="empty-state">
      <CircleAlert size={18} />
      <div>
        <strong>{title}</strong>
        <p>{body}</p>
      </div>
    </div>
  );
}

function AppHeader({
  runs,
  activeRunID,
  setActiveRunID,
  onSubmit,
  onCompare,
  onSettings,
  onCopyRun,
}) {
  const activeRun = runs.find((run) => run.id === activeRunID);
  return (
    <header className="app-header">
      <div className="brand">
        <div className="brand-mark">
          <AudioWaveform size={26} strokeWidth={2.2} />
        </div>
        <div>
          <div className="brand-title">Voice Eval Engine</div>
          <div className="brand-subtitle">Comparison Lab</div>
        </div>
      </div>

      <div className="run-picker">
        <span>Active Run</span>
        <select value={activeRunID} onChange={(event) => setActiveRunID(event.target.value)} disabled={!runs.length}>
          {runs.length ? (
            runs.map((run) => (
              <option key={run.id} value={run.id}>
                {run.id}
              </option>
            ))
          ) : (
            <option value="">No runs</option>
          )}
        </select>
        {activeRun && <StatusBadge status={activeRun.status} />}
        <IconButton label="Copy run id" onClick={() => onCopyRun(activeRunID)} disabled={!activeRunID}>
          <Copy size={15} />
        </IconButton>
      </div>

      <div className="header-actions">
        <button className="secondary-button" onClick={onCompare}>
          <Columns3 size={16} />
          Compare Runs
        </button>
        <button className="primary-button" onClick={onSubmit}>
          <Plus size={17} />
          Submit New Run
        </button>
      </div>

      <div className="utility-actions">
        <button className="ghost-button">
          <BookOpen size={16} />
          Docs
        </button>
        <button className="ghost-button" onClick={onSettings}>
          <Settings size={16} />
          Settings
        </button>
        <button className="avatar-button">JD</button>
      </div>
    </header>
  );
}

function Sidebar({ activeTab, setActiveTab }) {
  return (
    <aside className="sidebar">
      <nav className="side-nav" aria-label="Main navigation">
        {navItems.map((item) => {
          const Icon = item.icon;
          return (
            <button
              key={item.key}
              className={activeTab === item.key ? "active" : ""}
              onClick={() => setActiveTab(item.key)}
            >
              <Icon size={21} />
              <span>{item.label}</span>
            </button>
          );
        })}
      </nav>
      <button className="collapse-button">
        <ChevronLeft size={17} />
        Collapse
      </button>
    </aside>
  );
}

function FilterBar({ providerFilters, setProviderFilters, tagFilter, setTagFilter, statusFilter, setStatusFilter, clearFilters, targetCount, tagOptions }) {
  return (
    <section className="filter-bar">
      <div className="filter-group filter-targets">
        <div className="filter-label">
          Targets <span>{targetCount} / {targetCount}</span>
        </div>
        {["OpenAI", "Deepgram"].map((provider) => (
          <label className="toggle-pill" key={provider}>
            <input
              type="checkbox"
              checked={providerFilters[provider]}
              onChange={(event) => setProviderFilters({ ...providerFilters, [provider]: event.target.checked })}
            />
            <span className={`provider-dot ${providerDot(provider)}`} />
            {provider}
          </label>
        ))}
      </div>

      <label className="field-control">
        <span>Samples</span>
        <select value="all" onChange={() => {}} disabled>
          <option value="all">All Samples</option>
        </select>
      </label>

      <label className="field-control">
        <span>Tags</span>
        <select value={tagFilter} onChange={(event) => setTagFilter(event.target.value)}>
          <option value="all">All Tags</option>
          {tagOptions.map((tag) => (
            <option key={tag} value={tag}>
              {tag}
            </option>
          ))}
        </select>
      </label>

      <label className="field-control">
        <span>Status</span>
        <select value={statusFilter} onChange={(event) => setStatusFilter(event.target.value)}>
          <option value="all">All Statuses</option>
          <option value="completed">Completed</option>
          <option value="running">Running</option>
          <option value="failed">Failed</option>
        </select>
      </label>

      <button className="text-button filter-clear" onClick={clearFilters}>
        Clear filters
        <Filter size={15} />
      </button>
    </section>
  );
}

function Leaderboard({ targets, sampleCount, sortKey, sortDirection, setSort, primaryMetric, setPrimaryMetric, onExport, showColumns, setShowColumns, visibleColumns, setVisibleColumns }) {
  const columns = [
    ["wer", "WER"],
    ["cer", "CER"],
    ["rtf", "RTF"],
    ["latency", "Median Latency"],
    ["cost", "Cost / Min"],
  ];

  const toggleSort = (key) => {
    setSort((current) => ({
      key,
      direction: current.key === key && current.direction === "asc" ? "desc" : "asc",
    }));
  };

  const toggleColumn = (key) => {
    setVisibleColumns((current) => ({ ...current, [key]: !current[key] }));
  };

  return (
    <section className="surface leaderboard">
      <div className="section-header">
        <div>
          <h2>Leaderboard</h2>
          <p>Aggregate performance across {sampleCount} samples</p>
        </div>
        <div className="section-actions">
          <label className="inline-select">
            <span>Primary Metric</span>
            <select value={primaryMetric} onChange={(event) => setPrimaryMetric(event.target.value)}>
              <option value="wer">WER, lower better</option>
              <option value="cer">CER, lower better</option>
              <option value="rtf">RTF, lower better</option>
              <option value="latency">Latency, lower better</option>
              <option value="cost">Cost, lower better</option>
            </select>
          </label>
          <button className="secondary-button" onClick={onExport}>
            <Download size={16} />
            Export
          </button>
          <div className="popover-wrap">
            <IconButton label="Customize columns" onClick={() => setShowColumns(!showColumns)}>
              <Settings size={16} />
            </IconButton>
            {showColumns && (
              <div className="popover column-popover">
                {columns.map(([key, label]) => (
                  <label key={key}>
                    <input type="checkbox" checked={visibleColumns[key]} onChange={() => toggleColumn(key)} />
                    {label}
                  </label>
                ))}
              </div>
            )}
          </div>
        </div>
      </div>

      {targets.length ? (
        <div className="table-wrap">
          <table className="data-table">
            <thead>
              <tr>
                <th>Rank</th>
                <th>
                  <button onClick={() => toggleSort("label")}>Target</button>
                </th>
                <th>Provider</th>
                {columns.map(([key, label]) =>
                  visibleColumns[key] ? (
                    <th key={key}>
                      <button onClick={() => toggleSort(key)}>
                        {label}
                        {sortKey === key ? <span>{sortDirection === "asc" ? " asc" : " desc"}</span> : null}
                      </button>
                    </th>
                  ) : null,
                )}
                <th>Samples</th>
                <th>Status</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {targets.map((target, index) => (
                <tr key={target.id}>
                  <td className="rank-cell">
                    {index + 1}
                    {index === 0 && <Trophy size={15} />}
                  </td>
                  <td className="strong-cell">{target.label}</td>
                  <td>
                    <span className={`provider-dot ${providerDot(target.provider)}`} />
                    {target.provider}
                  </td>
                  {columns.map(([key]) =>
                    visibleColumns[key] ? (
                      <td key={key} className={key === primaryMetric || index === 0 ? "metric-good" : ""}>
                        {formatMetric(target.metrics[key], key)}
                      </td>
                    ) : null,
                  )}
                  <td>{target.samples}</td>
                  <td>
                    <StatusBadge status={target.status} />
                  </td>
                  <td>
                    <IconButton label="Target actions">
                      <MoreVertical size={16} />
                    </IconButton>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        <EmptyState title="No report results" body="This run has no completed task results in the backend report yet." />
      )}
    </section>
  );
}

function MetricComparison({ targets }) {
  const maxByMetric = Object.fromEntries(
    metricRows.map((row) => [row.key, Math.max(0, ...targets.map((target) => target.metrics[row.key]).filter((value) => typeof value === "number"))]),
  );
  return (
    <section className="surface metric-comparison">
      <div className="tab-strip compact-tabs">
        <button className="active">Metric Comparison</button>
        <button>Sample Comparison</button>
        <button>Error Analysis</button>
      </div>
      {targets.length ? (
        <div className="matrix" style={{ gridTemplateColumns: `210px repeat(${Math.max(targets.length, 1)}, minmax(170px, 1fr))` }}>
        <div className="matrix-heading">Aggregate metrics</div>
        {targets.map((target) => (
          <div className="matrix-target" key={target.id}>
            <div className="target-name">{target.label}</div>
            <div>
              <span className={`provider-dot ${providerDot(target.provider)}`} />
              {target.provider}
            </div>
          </div>
        ))}

        {metricRows.map((row) => (
          <div className="matrix-row" key={row.key}>
            <div className="metric-label">{row.label}</div>
            {targets.map((target) => {
              const value = target.metrics[row.key];
              return (
                <div className="matrix-cell" key={target.id}>
                  <MetricBar value={value} max={maxByMetric[row.key]} tone={target.provider === "OpenAI" ? "blue" : "green"} />
                  <div className="matrix-value">
                    <strong>{formatMetric(value, row.key)}</strong>
                  </div>
                </div>
              );
            })}
          </div>
        ))}
        </div>
      ) : (
        <EmptyState title="No metrics" body="Metrics will appear after the backend report has completed task results." />
      )}
    </section>
  );
}

function SampleComparison({ samples, targets, query, setQuery, tagFilter, setTagFilter, tagOptions, visibleSampleColumns, setVisibleSampleColumns }) {
  const [page, setPage] = useState(1);
  const [playingSample, setPlayingSample] = useState("");
  const pageSize = 5;
  const pageCount = Math.max(1, Math.ceil(samples.length / pageSize));
  const pageSamples = samples.slice((page - 1) * pageSize, page * pageSize);

  useEffect(() => {
    setPage(1);
  }, [samples.length, query, tagFilter]);

  const toggleSampleColumn = (id) => {
    setVisibleSampleColumns((current) => ({ ...current, [id]: !current[id] }));
  };

  return (
    <section className="surface sample-comparison">
      <div className="sample-toolbar">
        <div>
          <h2>Sample Comparison</h2>
          <p>Showing {samples.length ? (page - 1) * pageSize + 1 : 0}-{Math.min(page * pageSize, samples.length)} of {samples.length} samples</p>
        </div>
        <label className="search-field">
          <Search size={16} />
          <input value={query} onChange={(event) => setQuery(event.target.value)} placeholder="Search samples..." />
        </label>
        <label className="inline-select tag-select">
            <span>Tags</span>
            <select value={tagFilter} onChange={(event) => setTagFilter(event.target.value)}>
              <option value="all">All Tags</option>
              {tagOptions.map((tag) => (
                <option key={tag} value={tag}>
                  {tag}
                </option>
              ))}
            </select>
          </label>
        <div className="pager">
          <IconButton label="Previous sample page" onClick={() => setPage(Math.max(1, page - 1))}>
            <ChevronLeft size={16} />
          </IconButton>
          <span>
            {page} / {pageCount}
          </span>
          <IconButton label="Next sample page" onClick={() => setPage(Math.min(pageCount, page + 1))}>
            <ChevronRight size={16} />
          </IconButton>
        </div>
        <div className="popover-wrap">
          <IconButton label="Choose sample columns" className="wide-icon-button">
            <Columns3 size={16} />
            Columns
          </IconButton>
          <div className="hover-popover">
            {targets.map((target) => (
              <label key={target.id}>
                <input type="checkbox" checked={visibleSampleColumns[target.id]} onChange={() => toggleSampleColumn(target.id)} />
                {target.label}
              </label>
            ))}
          </div>
        </div>
      </div>

      {samples.length ? (
      <div className="table-wrap">
        <table className="data-table sample-table">
          <thead>
            <tr>
              <th>Sample ID</th>
              <th>Audio</th>
              <th>Duration</th>
              <th>Tag</th>
              <th>Ground Truth</th>
              {targets.map((target) =>
                visibleSampleColumns[target.id] ? (
                  <th key={target.id}>
                    {target.label}
                    <span>WER</span>
                  </th>
                ) : null,
              )}
              <th>Best</th>
            </tr>
          </thead>
          <tbody>
            {pageSamples.map((sample) => {
              const best = bestTargetForSample(sample, targets);
              return (
                <tr key={sample.id}>
                  <td className="strong-cell">{sample.id}</td>
                  <td>
                    <button
                      className="play-button"
                      onClick={() => setPlayingSample(playingSample === sample.id ? "" : sample.id)}
                      aria-label={`Play ${sample.audio}`}
                    >
                      {playingSample === sample.id ? <Pause size={14} /> : <Play size={14} />}
                    </button>
                    <span className="audio-time">{sample.duration === "-" ? sample.audio : `0:00 / ${sample.duration}`}</span>
                  </td>
                  <td>{sample.duration}</td>
                  <td>
                    <span className="tag-pill">{sample.tag}</span>
                  </td>
                  <td className="truth-cell">{sample.groundTruth}</td>
                  {targets.map((target) =>
                    visibleSampleColumns[target.id] ? (
                      <td key={target.id} className={sample.metrics[target.id] === 0 ? "metric-good" : ""}>
                        {formatMetric(sample.metrics[target.id], "wer")}
                      </td>
                    ) : null,
                  )}
                  <td>{best ? <Trophy size={16} className="winner-icon" /> : "-"}</td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
      ) : (
        <EmptyState title="No samples" body="Completed sample results from the backend report will appear here." />
      )}
    </section>
  );
}

function TasksView({ tasks, taskStatus, setTaskStatus }) {
  const filtered = taskStatus === "all" ? tasks : tasks.filter((task) => task.status === taskStatus);
  return (
    <section className="surface tall-panel">
      <div className="section-header">
        <div>
          <h2>Tasks</h2>
          <p>Worker-level task status, attempts, latency, and last errors.</p>
        </div>
        <label className="inline-select">
          <span>Status</span>
          <select value={taskStatus} onChange={(event) => setTaskStatus(event.target.value)}>
            <option value="all">All</option>
            <option value="pending">Pending</option>
            <option value="running">Running</option>
            <option value="succeeded">Succeeded</option>
            <option value="failed">Failed</option>
            <option value="canceled">Canceled</option>
          </select>
        </label>
      </div>
      {filtered.length ? (
      <div className="table-wrap">
        <table className="data-table">
          <thead>
            <tr>
              <th>Task</th>
              <th>Sample</th>
              <th>Target</th>
              <th>Provider</th>
              <th>Status</th>
              <th>Attempt</th>
              <th>Latency</th>
              <th>Last Error</th>
            </tr>
          </thead>
          <tbody>
            {filtered.map((task) => (
              <tr key={task.id}>
                <td className="mono-cell">{task.id}</td>
                <td>{task.sample}</td>
                <td>{task.target}</td>
                <td>
                  <span className={`provider-dot ${providerDot(task.provider)}`} />
                  {task.provider}
                </td>
                <td>
                  <StatusBadge status={task.status} />
                </td>
                <td>{task.attempt}</td>
                <td>{task.latency ? `${task.latency}ms` : "-"}</td>
                <td className={task.error ? "error-text" : ""}>{task.error || "-"}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      ) : (
        <EmptyState title="No tasks" body="No backend tasks match the current status filter." />
      )}
    </section>
  );
}

function TranscriptsView({ samples, targets }) {
  const [sampleID, setSampleID] = useState(samples[0]?.id || "");
  const sample = samples.find((item) => item.id === sampleID) || samples[0];
  useEffect(() => {
    if (!samples.some((item) => item.id === sampleID)) {
      setSampleID(samples[0]?.id || "");
    }
  }, [samples, sampleID]);
  return (
    <section className="surface tall-panel transcript-panel">
      <div className="section-header">
        <div>
          <h2>Transcript Comparison</h2>
          <p>Inspect target output against the ground truth for a selected sample.</p>
        </div>
        <label className="inline-select">
          <span>Sample</span>
          <select value={sampleID} onChange={(event) => setSampleID(event.target.value)}>
            {samples.map((item) => (
              <option key={item.id} value={item.id}>
                {item.id}
              </option>
            ))}
          </select>
        </label>
      </div>
      {sample ? (
        <>
          <div className="truth-box">
            <span>Ground Truth</span>
            <p>{sample.groundTruth}</p>
          </div>
          <div className="transcript-grid">
            {targets.map((target) => (
              <div className="transcript-row" key={target.id}>
                <div>
                  <strong>{target.label}</strong>
                  <span>
                    <span className={`provider-dot ${providerDot(target.provider)}`} />
                    {target.provider}
                  </span>
                </div>
                <p>{sample.transcripts[target.id] || "-"}</p>
                <div className="transcript-metrics">
                  <span>WER {formatMetric(sample.metrics[target.id], "wer")}</span>
                  <span>Latency {formatMetric(target.metrics.latency, "latency")}</span>
                  <span>Cost {formatMetric(target.metrics.cost, "cost")}</span>
                </div>
              </div>
            ))}
          </div>
        </>
      ) : (
        <EmptyState title="No transcripts" body="Completed backend results with transcripts will appear here." />
      )}
    </section>
  );
}

function MetricsView({ targets }) {
  if (!targets.length) {
    return (
      <section className="surface tall-panel">
        <div className="section-header">
          <div>
            <h2>Metric Deep Dive</h2>
            <p>Compare aggregate quality, runtime, latency, and cost tradeoffs.</p>
          </div>
        </div>
        <EmptyState title="No metrics" body="No backend report metrics are available for the selected run." />
      </section>
    );
  }
  return (
    <section className="surface tall-panel">
      <div className="section-header">
        <div>
          <h2>Metric Deep Dive</h2>
          <p>Compare aggregate quality, runtime, latency, and cost tradeoffs.</p>
        </div>
      </div>
      <div className="metric-card-grid">
        {metricRows.map((row) => {
          const candidates = targets.filter((target) => typeof target.metrics[row.key] === "number");
          const best = candidates.sort((a, b) => a.metrics[row.key] - b.metrics[row.key])[0];
          if (!best) return null;
          const max = Math.max(...candidates.map((target) => target.metrics[row.key]));
          return (
            <div className="metric-card" key={row.key}>
              <span>{row.label}</span>
              <strong>{formatMetric(best.metrics[row.key], row.key)}</strong>
              <p>Best target: {best.label}</p>
              <MetricBar value={best.metrics[row.key]} max={max} tone={best.provider === "OpenAI" ? "blue" : "green"} />
            </div>
          );
        })}
      </div>
    </section>
  );
}

function RawEventsView({ events }) {
  const [selected, setSelected] = useState(null);
  useEffect(() => {
    setSelected(events[0] || null);
  }, [events]);
  const exportEvents = () => {
    const blob = new Blob([JSON.stringify(events, null, 2)], { type: "application/json" });
    const url = URL.createObjectURL(blob);
    const link = document.createElement("a");
    link.href = url;
    link.download = "raw-events.json";
    link.click();
    URL.revokeObjectURL(url);
  };
  return (
    <section className="surface tall-panel raw-panel">
      <div className="section-header">
        <div>
          <h2>Raw Events</h2>
          <p>Provider and worker events normalized into a call-level trace.</p>
        </div>
        <button className="secondary-button" onClick={exportEvents} disabled={!events.length}>
          <Download size={16} />
          Export JSON
        </button>
      </div>
      {events.length ? (
        <div className="raw-layout">
          <div className="event-stream">
            {events.map((event) => (
              <button key={`${event.attempt_id}-${event.seq}-${event.created_at}`} className={selected === event ? "selected" : ""} onClick={() => setSelected(event)}>
                <span className="mono-cell">{formatElapsedMS(event.elapsed_ms)}</span>
                <span>{titleProvider(event.provider)}</span>
                <span className="event-type">{event.normalized_type}</span>
                <span>{event.text || event.provider_event_type || "-"}</span>
              </button>
            ))}
          </div>
          <pre className="json-pane">{JSON.stringify(selected || {}, null, 2)}</pre>
        </div>
      ) : (
        <EmptyState title="No raw events" body="No transcript events were recorded for this run." />
      )}
    </section>
  );
}

function RunsView({ runs, setActiveRunID }) {
  return (
    <section className="surface tall-panel">
      <div className="section-header">
        <div>
          <h2>Runs</h2>
          <p>Recent local evaluation runs and their processing state.</p>
        </div>
      </div>
      <div className="run-list">
        {runs.length ? (
          runs.map((run) => (
            <button key={run.id} onClick={() => setActiveRunID(run.id)}>
              <div>
                <strong>{run.id}</strong>
                <span>{run.started}</span>
              </div>
              <StatusBadge status={run.status} />
              <span>{run.counts.succeeded} / {run.counts.total} tasks</span>
            </button>
          ))
        ) : (
          <EmptyState title="No runs" body="Submit a run through the backend API to populate this list." />
        )}
      </div>
    </section>
  );
}

function RightRail({ run, onRefresh, onCancel, onCompare, onExport }) {
  const counts = run.counts;
  const complete = counts.total ? Math.round((counts.succeeded / counts.total) * 100) : 0;
  return (
    <aside className="right-rail">
      <section className="surface rail-card">
        <div className="rail-header">
          <h3>Run Summary</h3>
          <IconButton label="Refresh run" onClick={onRefresh}>
            <RefreshCw size={16} />
          </IconButton>
        </div>
        <dl className="summary-list">
          <div>
            <dt>Run ID</dt>
            <dd className="mono-cell">{run.id}</dd>
          </div>
          <div>
            <dt>Status</dt>
            <dd>
              <StatusBadge status={run.status} />
            </dd>
          </div>
          <div>
            <dt>Started</dt>
            <dd>{run.started}</dd>
          </div>
          <div>
            <dt>{run.status === "completed" ? "Completed" : "Updated"}</dt>
            <dd>{run.completed || "just now"}</dd>
          </div>
          <div>
            <dt>Duration</dt>
            <dd>{run.duration}</dd>
          </div>
          <div>
            <dt>Samples</dt>
            <dd>{run.samples}</dd>
          </div>
          <div>
            <dt>Targets</dt>
            <dd>{run.targets}</dd>
          </div>
          <div>
            <dt>Total Audio</dt>
            <dd>{run.totalAudio}</dd>
          </div>
        </dl>
      </section>

      <section className="surface rail-card">
        <h3>Task Progress</h3>
        <div className="progress-copy">
          {counts.succeeded} / {counts.total} ({complete}%)
        </div>
        <div className="progress-track">
          <span style={{ width: `${complete}%` }} />
        </div>
        <div className="progress-list">
          <ProgressRow label="Completed" value={counts.succeeded} total={counts.total} tone="green" />
          <ProgressRow label="Running" value={counts.running} total={counts.total} tone="blue" />
          <ProgressRow label="Failed" value={counts.failed} total={counts.total} tone="red" />
          <ProgressRow label="Canceled" value={counts.canceled} total={counts.total} tone="gray" />
        </div>
      </section>

      <section className="surface rail-card">
        <h3>System Health</h3>
        <ul className="health-list">
          <li>
            <CheckCircle2 size={17} /> Backend run status: {statusLabel[run.status] || run.status}
          </li>
          <li>
            {counts.failed > 0 ? <CircleAlert size={17} /> : <CheckCircle2 size={17} />} {counts.failed} task failures
          </li>
          <li>
            <CheckCircle2 size={17} /> {counts.succeeded} / {counts.total} tasks succeeded
          </li>
        </ul>
      </section>

      <section className="surface rail-card quick-actions">
        <h3>Quick Actions</h3>
        <button className="secondary-button" onClick={onCompare}>
          <Columns3 size={16} />
          Compare Runs
        </button>
        <button className="secondary-button" onClick={onExport}>
          <Download size={16} />
          Export Report
        </button>
        <button className="danger-button" onClick={onCancel} disabled={["canceled", "completed", "completed_with_failures", "failed"].includes(run.status)}>
          <XCircle size={16} />
          Cancel Run
        </button>
      </section>
    </aside>
  );
}

function ProgressRow({ label, value, total, tone }) {
  const pct = total ? Math.round((value / total) * 100) : 0;
  return (
    <div className="progress-row">
      <span className={`progress-dot dot-${tone}`} />
      <span>{label}</span>
      <strong>
        {value} ({pct}%)
      </strong>
    </div>
  );
}

function SubmitDrawer({ open, onClose, onSubmit, submitState }) {
  const [form, setForm] = useState(defaultForm);
  const [jsonError, setJsonError] = useState("");

  useEffect(() => {
    if (open) setJsonError("");
  }, [open]);

  if (!open) return null;

  const updateTarget = (index, key, value) => {
    setForm((current) => ({
      ...current,
      targets: current.targets.map((target, targetIndex) => (targetIndex === index ? { ...target, [key]: value } : target)),
    }));
  };

  const updateSample = (index, key, value) => {
    setForm((current) => ({
      ...current,
      samples: current.samples.map((sample, sampleIndex) => (sampleIndex === index ? { ...sample, [key]: value } : sample)),
    }));
  };

  const addTarget = () => {
    setForm((current) => ({
      ...current,
      targets: [...current.targets, blankTarget()],
    }));
  };

  const addSample = () => {
    setForm((current) => ({
      ...current,
      samples: [...current.samples, blankSample()],
    }));
  };

  const removeSample = (index) => {
    setForm((current) => ({ ...current, samples: current.samples.filter((_, sampleIndex) => sampleIndex !== index) }));
  };

  const submit = () => {
    try {
      form.targets.forEach((target) => {
        JSON.parse(target.params || "{}");
        JSON.parse(target.pricing || "{}");
      });
    } catch (error) {
      setJsonError(`Invalid target JSON: ${error.message}`);
      return;
    }
    setJsonError("");
    onSubmit(form);
  };

  return (
    <div className="drawer-layer" role="dialog" aria-modal="true" aria-label="Submit new run">
      <button className="drawer-backdrop" onClick={onClose} aria-label="Close submit drawer" />
      <aside className="submit-drawer">
        <div className="drawer-header">
          <div>
            <h2>Submit New Run</h2>
            <p>Build a provider x sample evaluation request.</p>
          </div>
          <IconButton label="Close" onClick={onClose}>
            <X size={18} />
          </IconButton>
        </div>

        <div className="drawer-body">
          <section className="drawer-section">
            <div className="drawer-section-header">
              <h3>Run Settings</h3>
            </div>
            <div className="form-grid two">
              <label>
                <span>Repetitions</span>
                <input type="number" min="1" value={form.repetitions} onChange={(event) => setForm({ ...form, repetitions: Number(event.target.value) })} />
              </label>
              <label>
                <span>Priority</span>
                <input type="number" value={form.priority} onChange={(event) => setForm({ ...form, priority: Number(event.target.value) })} />
              </label>
            </div>
          </section>

          <section className="drawer-section">
            <div className="drawer-section-header">
              <h3>Targets</h3>
              <button className="secondary-button small-button" onClick={addTarget}>
                <Plus size={15} />
                Add Target
              </button>
            </div>
            {form.targets.map((target, index) => (
              <div className="target-editor" key={`${target.id}-${index}`}>
                <div className="form-grid two">
                  <label>
                    <span>Target ID</span>
                    <input value={target.id} onChange={(event) => updateTarget(index, "id", event.target.value)} />
                  </label>
                  <label>
                    <span>Provider</span>
                    <select value={target.provider} onChange={(event) => updateTarget(index, "provider", event.target.value)}>
                      <option value="openai">openai</option>
                      <option value="deepgram">deepgram</option>
                    </select>
                  </label>
                  <label>
                    <span>Model</span>
                    <input value={target.model} onChange={(event) => updateTarget(index, "model", event.target.value)} />
                  </label>
                  <label>
                    <span>API Key</span>
                    <input type="password" value={target.api_key} onChange={(event) => updateTarget(index, "api_key", event.target.value)} />
                  </label>
                </div>
                <label>
                  <span>Params JSON</span>
                  <textarea value={target.params} onChange={(event) => updateTarget(index, "params", event.target.value)} />
                </label>
              </div>
            ))}
          </section>

          <section className="drawer-section">
            <div className="drawer-section-header">
              <h3>Samples</h3>
              <button className="secondary-button small-button" onClick={addSample}>
                <Plus size={15} />
                Add Sample
              </button>
            </div>
            {form.samples.map((sample, index) => (
              <div className="sample-editor" key={`${sample.id}-${index}`}>
                <div className="form-grid two">
                  <label>
                    <span>Sample ID</span>
                    <input value={sample.id} onChange={(event) => updateSample(index, "id", event.target.value)} />
                  </label>
                  <label>
                    <span>Language</span>
                    <input value={sample.language} onChange={(event) => updateSample(index, "language", event.target.value)} />
                  </label>
                </div>
                <label>
                  <span>Audio Path</span>
                  <input value={sample.audio_path} onChange={(event) => updateSample(index, "audio_path", event.target.value)} />
                </label>
                <label>
                  <span>Ground Truth</span>
                  <textarea value={sample.ground_truth} onChange={(event) => updateSample(index, "ground_truth", event.target.value)} />
                </label>
                <div className="sample-editor-footer">
                  <label>
                    <span>Tags</span>
                    <input value={sample.tags} onChange={(event) => updateSample(index, "tags", event.target.value)} />
                  </label>
                  <button className="ghost-button danger-copy" onClick={() => removeSample(index)} disabled={form.samples.length === 1}>
                    Remove
                  </button>
                </div>
              </div>
            ))}
          </section>

          {jsonError && <div className="form-error"><CircleAlert size={16} /> {jsonError}</div>}
          {submitState && <div className={`form-note ${submitState.type}`}>{submitState.message}</div>}
        </div>

        <div className="drawer-footer">
          <button className="secondary-button" onClick={onClose}>Cancel</button>
          <button className="primary-button" onClick={submit} disabled={submitState?.type === "loading"}>
            {submitState?.type === "loading" ? <Loader2 size={17} className="spin" /> : <Upload size={17} />}
            Submit Run
          </button>
        </div>
      </aside>
    </div>
  );
}

function CompareModal({ open, onClose, runs, targets }) {
  if (!open) return null;
  return (
    <div className="modal-layer" role="dialog" aria-modal="true" aria-label="Compare runs">
      <button className="modal-backdrop" onClick={onClose} aria-label="Close compare dialog" />
      <section className="modal-card">
        <div className="drawer-header">
          <div>
            <h2>Compare Runs</h2>
            <p>Select runs and targets to compare side by side.</p>
          </div>
          <IconButton label="Close compare" onClick={onClose}>
            <X size={18} />
          </IconButton>
        </div>
        <div className="compare-grid">
          <div>
            <h3>Runs</h3>
            {runs.map((run) => (
              <label className="check-row" key={run.id}>
                <input type="checkbox" defaultChecked />
                <span>{run.id}</span>
                <StatusBadge status={run.status} />
              </label>
            ))}
          </div>
          <div>
            <h3>Targets</h3>
            {targets.map((target) => (
              <label className="check-row" key={target.id}>
                <input type="checkbox" defaultChecked />
                <span>{target.label}</span>
                <span className={`provider-dot ${providerDot(target.provider)}`} />
              </label>
            ))}
          </div>
        </div>
        <div className="drawer-footer">
          <button className="secondary-button" onClick={onClose}>Cancel</button>
          <button className="primary-button" onClick={onClose}>Apply Compare View</button>
        </div>
      </section>
    </div>
  );
}

function SettingsModal({ open, onClose, apiBase, setApiBase }) {
  if (!open) return null;
  return (
    <div className="modal-layer" role="dialog" aria-modal="true" aria-label="Settings">
      <button className="modal-backdrop" onClick={onClose} aria-label="Close settings" />
      <section className="modal-card settings-card">
        <div className="drawer-header">
          <div>
            <h2>Settings</h2>
            <p>Local API and refresh preferences.</p>
          </div>
          <IconButton label="Close settings" onClick={onClose}>
            <X size={18} />
          </IconButton>
        </div>
        <label className="settings-field">
          <span>Backend API Base</span>
          <input value={apiBase} onChange={(event) => setApiBase(event.target.value)} placeholder="Leave empty to use the current /api proxy" />
        </label>
        <div className="drawer-footer">
          <button className="primary-button" onClick={onClose}>Done</button>
        </div>
      </section>
    </div>
  );
}

export function App() {
  const [runs, setRuns] = useState([]);
  const [activeRunID, setActiveRunID] = useState("");
  const [activeTab, setActiveTab] = useState("overview");
  const [providerFilters, setProviderFilters] = useState({ OpenAI: true, Deepgram: true });
  const [tagFilter, setTagFilter] = useState("all");
  const [statusFilter, setStatusFilter] = useState("all");
  const [query, setQuery] = useState("");
  const [taskStatus, setTaskStatus] = useState("all");
  const [primaryMetric, setPrimaryMetric] = useState("wer");
  const [sort, setSort] = useState({ key: "wer", direction: "asc" });
  const [showColumns, setShowColumns] = useState(false);
  const [visibleColumns, setVisibleColumns] = useState({ wer: true, cer: true, rtf: true, latency: true, cost: true });
  const [visibleSampleColumns, setVisibleSampleColumns] = useState({});
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [compareOpen, setCompareOpen] = useState(false);
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [submitState, setSubmitState] = useState(null);
  const [toast, setToast] = useState("");
  const [apiBase, setApiBase] = useState("");
  const [isLoadingRuns, setIsLoadingRuns] = useState(true);
  const [loadError, setLoadError] = useState("");
  const [reportsByRunID, setReportsByRunID] = useState({});
  const [apiTasksByRunID, setApiTasksByRunID] = useState({});
  const [eventsByRunID, setEventsByRunID] = useState({});

  const activeRun = runs.find((run) => run.id === activeRunID) || null;
  const activeReport = activeRun ? reportsByRunID[activeRun.id] : null;
  const liveTargets = useMemo(() => targetsFromReport(activeReport), [activeReport]);
  const displayTargets = liveTargets;
  const liveSamples = useMemo(() => samplesFromReport(activeReport, displayTargets), [activeReport, displayTargets]);
  const displaySamples = liveSamples;
  const liveTasks = useMemo(() => tasksFromApi(activeRun ? apiTasksByRunID[activeRun.id] : []), [apiTasksByRunID, activeRun?.id]);
  const displayTasks = liveTasks;
  const displayEvents = activeRun ? eventsByRunID[activeRun.id] || [] : [];
  const tagOptions = useMemo(() => {
    const tags = new Set();
    displaySamples.forEach((sample) => {
      (sample.tags || []).forEach((tag) => {
        if (tag) tags.add(tag);
      });
    });
    return [...tags].sort();
  }, [displaySamples]);

  const apiPath = (path) => (apiBase ? `${apiBase.replace(/\/$/, "")}${path}` : path);

  const loadRuns = async (options = {}) => {
    if (!options.silent) setIsLoadingRuns(true);
    try {
      const response = await fetch(apiPath("/api/v1/runs?limit=100"));
      const body = await response.json();
      if (!response.ok) throw new Error(body.error?.message || "run list fetch failed");
      const nextRuns = (body.data.runs || []).map(mapApiRunSummary);
      const requestedRunID = Number(new URLSearchParams(window.location.search).get("run_id"));
      const requestedID = Number.isFinite(requestedRunID) && requestedRunID > 0 ? `run_${requestedRunID}` : "";
      setRuns(nextRuns);
      setActiveRunID((current) => {
        if (options.preferredRunID && nextRuns.some((run) => run.id === options.preferredRunID)) return options.preferredRunID;
        if (current && nextRuns.some((run) => run.id === current)) return current;
        if (requestedID && nextRuns.some((run) => run.id === requestedID)) return requestedID;
        return nextRuns[0]?.id || "";
      });
      setLoadError("");
      return nextRuns;
    } catch (error) {
      setLoadError(error.message);
      if (!options.silent) setToast(`Live API unavailable: ${error.message}`);
      return [];
    } finally {
      if (!options.silent) setIsLoadingRuns(false);
    }
  };

  const loadLiveRun = async (run = activeRun, options = {}) => {
    if (!run?.apiID) return false;
    try {
      const [runResponse, tasksResponse, reportResponse, eventsResponse] = await Promise.all([
        fetch(apiPath(`/api/v1/runs/${run.apiID}`)),
        fetch(apiPath(`/api/v1/runs/${run.apiID}/tasks`)),
        fetch(apiPath(`/api/v1/runs/${run.apiID}/report`)),
        fetch(apiPath(`/api/v1/runs/${run.apiID}/events?limit=1000`)),
      ]);
      const runBody = await runResponse.json();
      const tasksBody = await tasksResponse.json();
      const reportBody = await reportResponse.json();
      const eventsBody = await eventsResponse.json();
      if (!runResponse.ok) throw new Error(runBody.error?.message || "run fetch failed");
      const reportData = reportResponse.ok ? reportBody.data : null;
      const mapped = mapApiRun(runBody.data.run, runBody.data.tasks, runBody.data.stats);
      setRuns((currentRuns) =>
        currentRuns.some((item) => item.id === run.id)
          ? currentRuns.map((item) => (item.id === run.id ? mapped : item))
          : [mapped, ...currentRuns],
      );
      if (tasksResponse.ok) {
        setApiTasksByRunID((current) => ({ ...current, [run.id]: tasksBody.data.tasks || [] }));
      }
      if (reportData) {
        setReportsByRunID((current) => ({ ...current, [run.id]: reportData }));
      }
      if (eventsResponse.ok) {
        setEventsByRunID((current) => ({ ...current, [run.id]: eventsBody.data.events || [] }));
      }
      if (!options.silent) setToast("Live run refreshed");
      return true;
    } catch (error) {
      if (!options.silent) setToast(`Live API unavailable: ${error.message}`);
      return false;
    }
  };

  useEffect(() => {
    loadRuns();
  }, []);

  useEffect(() => {
    if (!activeRun?.apiID) return undefined;
    let canceled = false;
    const poll = async () => {
      if (!canceled) await loadLiveRun(activeRun, { silent: true });
    };
    poll();
    const timer = window.setInterval(poll, 2200);
    return () => {
      canceled = true;
      window.clearInterval(timer);
    };
  }, [activeRun?.apiID, activeRun?.id]);

  useEffect(() => {
    setVisibleSampleColumns((current) => {
      const next = { ...current };
      let changed = false;
      displayTargets.forEach((target) => {
        if (next[target.id] === undefined) {
          next[target.id] = true;
          changed = true;
        }
      });
      return changed ? next : current;
    });
  }, [displayTargets]);

  useEffect(() => {
    if (!toast) return undefined;
    const timer = window.setTimeout(() => setToast(""), 2800);
    return () => window.clearTimeout(timer);
  }, [toast]);

  const filteredTargets = useMemo(() => {
    const filtered = displayTargets.filter((target) => {
      const providerOK = providerFilters[target.provider];
      const statusOK = statusFilter === "all" || target.status === statusFilter;
      return providerOK && statusOK;
    });
    return [...filtered].sort((a, b) => {
      let left = sort.key === "label" ? a.label : a.metrics[sort.key];
      let right = sort.key === "label" ? b.label : b.metrics[sort.key];
      if (typeof left === "string") {
        left = left.toLowerCase();
        right = right.toLowerCase();
      } else {
        left = typeof left === "number" ? left : Number.POSITIVE_INFINITY;
        right = typeof right === "number" ? right : Number.POSITIVE_INFINITY;
      }
      if (left < right) return sort.direction === "asc" ? -1 : 1;
      if (left > right) return sort.direction === "asc" ? 1 : -1;
      return 0;
    });
  }, [displayTargets, providerFilters, sort, statusFilter]);

  const filteredSamples = useMemo(() => {
    return displaySamples.filter((sample) => {
      const queryOK =
        !query ||
        sample.id.toLowerCase().includes(query.toLowerCase()) ||
        sample.groundTruth.toLowerCase().includes(query.toLowerCase()) ||
        sample.audio.toLowerCase().includes(query.toLowerCase());
      const tagOK = tagFilter === "all" || (sample.tags || []).includes(tagFilter);
      return queryOK && tagOK;
    });
  }, [displaySamples, query, tagFilter]);

  const clearFilters = () => {
    setProviderFilters({ OpenAI: true, Deepgram: true });
    setTagFilter("all");
    setStatusFilter("all");
    setQuery("");
  };

  const exportReport = () => {
    if (!activeRun || !filteredTargets.length) {
      setToast("No report data to export");
      return;
    }
    const header = ["target", "provider", "wer", "cer", "rtf", "latency", "cost"];
    const rows = filteredTargets.map((target) => [
      target.label,
      target.provider,
      target.metrics.wer,
      target.metrics.cer,
      target.metrics.rtf,
      target.metrics.latency,
      target.metrics.cost,
    ]);
    const csv = [header, ...rows].map((row) => row.join(",")).join("\n");
    const blob = new Blob([csv], { type: "text/csv" });
    const url = URL.createObjectURL(blob);
    const link = document.createElement("a");
    link.href = url;
    link.download = `${activeRun.id}-report.csv`;
    link.click();
    URL.revokeObjectURL(url);
    setToast("Report CSV exported");
  };

  const copyRunID = async (runID) => {
    if (!runID) return;
    try {
      await navigator.clipboard.writeText(runID);
      setToast("Run ID copied");
    } catch {
      setToast("Copy unavailable in this browser");
    }
  };

  const refreshRun = () => {
    if (activeRun?.apiID) {
      loadLiveRun(activeRun);
      return;
    }
    loadRuns();
  };

  const cancelRun = async () => {
    if (!activeRun?.apiID) return;
    try {
      const response = await fetch(apiPath(`/api/v1/runs/${activeRun.apiID}/cancel`), { method: "POST" });
      const body = await response.json();
      if (!response.ok) throw new Error(body.error?.message || "cancel failed");
      await loadLiveRun(activeRun, { silent: true });
      setToast("Run canceled");
    } catch (error) {
      setToast(`Cancel failed: ${error.message}`);
    }
  };

  const buildPayload = (form) => ({
    priority: Number(form.priority),
    repetitions: Number(form.repetitions),
    targets: form.targets.map((target) => ({
      id: target.id,
      provider: target.provider,
      model: target.model,
      api_key: target.api_key,
      params: JSON.parse(target.params || "{}"),
      pricing: JSON.parse(target.pricing || "{}"),
    })),
    samples: form.samples.map((sample) => ({
      id: sample.id,
      audio_path: sample.audio_path,
      language: sample.language,
      ground_truth: sample.ground_truth,
      tags: sample.tags.split(",").map((tag) => tag.trim()).filter(Boolean),
    })),
  });

  const submitRun = async (form) => {
    const payload = buildPayload(form);
    setSubmitState({ type: "loading", message: "Submitting to backend API..." });
    try {
      const response = await fetch(apiPath("/api/v1/runs"), {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      });
      const body = await response.json();
      if (!response.ok) throw new Error(body.error?.message || "API submit failed");
      const runID = `run_${body.data.run_id}`;
      setActiveRunID(runID);
      await loadRuns({ preferredRunID: runID, silent: true });
      setSubmitState({ type: "success", message: `Submitted to API as run ${body.data.run_id}` });
      window.setTimeout(() => {
        setDrawerOpen(false);
        setSubmitState(null);
      }, 700);
    } catch (error) {
      setSubmitState({ type: "error", message: `Backend API did not accept the request: ${error.message}` });
    }
  };

  const mainView = () => {
    if (isLoadingRuns) return <EmptyState title="Loading runs" body="Fetching run list from the backend API." />;
    if (loadError) return <EmptyState title="Live API unavailable" body={loadError} />;
    if (!activeRun) return <EmptyState title="No runs in DB" body="Submit a backend run to start viewing real evaluation data." />;
    if (activeTab === "tasks") return <TasksView tasks={displayTasks} taskStatus={taskStatus} setTaskStatus={setTaskStatus} />;
    if (activeTab === "transcripts") return <TranscriptsView samples={filteredSamples} targets={filteredTargets} />;
    if (activeTab === "metrics") return <MetricsView targets={filteredTargets} />;
    if (activeTab === "raw") return <RawEventsView events={displayEvents} />;
    if (activeTab === "runs") return <RunsView runs={runs} setActiveRunID={setActiveRunID} />;
    return (
      <>
        <Leaderboard
          targets={filteredTargets}
          sortKey={sort.key}
          sortDirection={sort.direction}
          setSort={setSort}
          primaryMetric={primaryMetric}
          setPrimaryMetric={setPrimaryMetric}
          onExport={exportReport}
          sampleCount={displaySamples.length}
          showColumns={showColumns}
          setShowColumns={setShowColumns}
          visibleColumns={visibleColumns}
          setVisibleColumns={setVisibleColumns}
        />
        <MetricComparison targets={filteredTargets} />
        <SampleComparison
          samples={filteredSamples}
          targets={filteredTargets}
          query={query}
          setQuery={setQuery}
          tagFilter={tagFilter}
          setTagFilter={setTagFilter}
          tagOptions={tagOptions}
          visibleSampleColumns={visibleSampleColumns}
          setVisibleSampleColumns={setVisibleSampleColumns}
        />
      </>
    );
  };

  return (
    <div className="app-shell">
      <AppHeader
        runs={runs}
        activeRunID={activeRunID}
        setActiveRunID={setActiveRunID}
        onSubmit={() => setDrawerOpen(true)}
        onCompare={() => setCompareOpen(true)}
        onSettings={() => setSettingsOpen(true)}
        onCopyRun={copyRunID}
      />
      <div className="workspace">
        <Sidebar activeTab={activeTab} setActiveTab={setActiveTab} />
        <main className="main-pane">
          <FilterBar
            providerFilters={providerFilters}
            setProviderFilters={setProviderFilters}
            tagFilter={tagFilter}
            setTagFilter={setTagFilter}
            statusFilter={statusFilter}
            setStatusFilter={setStatusFilter}
            clearFilters={clearFilters}
            targetCount={displayTargets.length}
            tagOptions={tagOptions}
          />
          {mainView()}
        </main>
        {activeRun ? (
          <RightRail
            run={activeRun}
            onRefresh={refreshRun}
            onCancel={cancelRun}
            onCompare={() => setCompareOpen(true)}
            onExport={exportReport}
          />
        ) : (
          <aside className="right-rail">
            <section className="surface rail-card">
              <h3>Run Summary</h3>
              <EmptyState title="No active run" body="The backend run list is empty or unavailable." />
            </section>
          </aside>
        )}
      </div>
      <SubmitDrawer open={drawerOpen} onClose={() => setDrawerOpen(false)} onSubmit={submitRun} submitState={submitState} />
      <CompareModal open={compareOpen} onClose={() => setCompareOpen(false)} runs={runs} targets={displayTargets} />
      <SettingsModal open={settingsOpen} onClose={() => setSettingsOpen(false)} apiBase={apiBase} setApiBase={setApiBase} />
      {toast && <div className="toast">{toast}</div>}
    </div>
  );
}
