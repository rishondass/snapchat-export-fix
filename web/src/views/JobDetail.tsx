import { useCallback, useEffect, useState } from 'react';
import { api, errorMessage, Job, JobWarning, Unit, urls } from '../api';
import { formatBytes, formatDate, formatPercent } from '../format';
import { useSSE } from '../hooks/useSSE';
import {
  completedOf,
  EmptyState,
  ErrorBanner,
  ProgressBar,
  SeverityDot,
  Spinner,
  StateBadge,
} from '../components/ui';

interface Props {
  id: number;
  onBack: () => void;
  onWarnings: () => void;
  onOutput: () => void;
}

const ACTIVE_STATES = new Set(['created', 'planning', 'ready', 'running', 'paused']);

export function JobDetail({ id, onBack, onWarnings, onOutput }: Props) {
  const [job, setJob] = useState<Job | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);
  const [busy, setBusy] = useState<string | null>(null);
  const [ticker, setTicker] = useState<JobWarning[]>([]);
  const [failedUnits, setFailedUnits] = useState<Unit[] | null>(null);
  const [showFailed, setShowFailed] = useState(false);

  const load = useCallback(async () => {
    try {
      setJob(await api.getJob(id));
      setLoadError(null);
    } catch (e) {
      setLoadError(errorMessage(e));
    }
  }, [id]);

  useEffect(() => {
    setJob(null);
    setTicker([]);
    setFailedUnits(null);
    setShowFailed(false);
    void load();
  }, [load]);

  // Light poll as a safety net while the job is active; SSE covers the rest.
  useEffect(() => {
    if (!job || !ACTIVE_STATES.has(job.state)) return;
    const t = setInterval(() => void load(), 5000);
    return () => clearInterval(t);
  }, [job, load]);

  useSSE(id, (ev) => {
    switch (ev.type) {
      case 'progress':
        setJob((j) => (j ? { ...j, counts: ev.data } : j));
        break;
      case 'state':
        setJob((j) => (j ? { ...j, state: ev.data.state } : j));
        void load();
        break;
      case 'warning':
        setTicker((t) => [ev.data, ...t].slice(0, 5));
        setJob((j) => {
          if (!j) return j;
          const wc = { ...j.warningCounts };
          if (ev.data.severity === 2) wc.error += 1;
          else if (ev.data.severity === 1) wc.warn += 1;
          else wc.info += 1;
          return { ...j, warningCounts: wc };
        });
        break;
      case 'done':
        void load();
        break;
      case 'unit':
        // Per-unit updates are reflected via the aggregated progress events.
        break;
    }
  });

  const act = async (name: string, fn: () => Promise<unknown>) => {
    setBusy(name);
    setActionError(null);
    try {
      await fn();
      await load();
    } catch (e) {
      setActionError(errorMessage(e));
    } finally {
      setBusy(null);
    }
  };

  const loadFailedUnits = async () => {
    setShowFailed(true);
    try {
      const res = await api.getUnits(id, 'failed');
      setFailedUnits(res.units);
    } catch (e) {
      setActionError(errorMessage(e));
    }
  };

  if (loadError && !job) {
    return (
      <section>
        <button className="btn btn-ghost btn-sm" onClick={onBack}>
          ← All jobs
        </button>
        <ErrorBanner>{loadError}</ErrorBanner>
      </section>
    );
  }
  if (!job) {
    return (
      <section className="pad-lg center">
        <Spinner label="Loading job…" />
      </section>
    );
  }

  const units = job.plan?.units ?? 0;
  const completed = completedOf(job.counts);
  const fraction = units > 0 ? completed / units : 0;
  const totalWarnings = job.warningCounts.info + job.warningCounts.warn + job.warningCounts.error;

  const canStart = job.state === 'created' || job.state === 'ready';
  const canResume = job.state === 'paused';
  const canPause = job.state === 'running';
  const canCancel = job.state === 'running' || job.state === 'paused';
  const canRetry =
    (job.state === 'done' || job.state === 'failed' || job.state === 'cancelled') &&
    job.counts.failed > 0;

  return (
    <section>
      <div className="page-head">
        <div>
          <button className="btn btn-ghost btn-sm" onClick={onBack}>
            ← All jobs
          </button>
          <h1 className="job-title">
            Job #{job.id} <StateBadge state={job.state} queued={job.queued} />
          </h1>
          <p className="page-sub">
            Created {formatDate(job.createdAt)}
            {job.plan ? <> · {formatBytes(job.plan.inputBytes)} input · {units.toLocaleString()} units</> : null}
          </p>
        </div>
        <div className="btn-row">
          {canStart ? (
            <button
              className="btn btn-primary"
              disabled={busy !== null}
              onClick={() => void act('start', () => api.startJob(id))}
            >
              {busy === 'start' ? 'Starting…' : '▶ Start'}
            </button>
          ) : null}
          {canResume ? (
            <button
              className="btn btn-primary"
              disabled={busy !== null}
              onClick={() => void act('start', () => api.startJob(id))}
            >
              {busy === 'start' ? 'Resuming…' : '▶ Resume'}
            </button>
          ) : null}
          {canPause ? (
            <button
              className="btn"
              disabled={busy !== null}
              onClick={() => void act('pause', () => api.pauseJob(id))}
            >
              {busy === 'pause' ? 'Pausing…' : '⏸ Pause'}
            </button>
          ) : null}
          {canCancel ? (
            <button
              className="btn btn-danger"
              disabled={busy !== null}
              onClick={() => void act('cancel', () => api.cancelJob(id))}
            >
              {busy === 'cancel' ? 'Cancelling…' : '✕ Cancel'}
            </button>
          ) : null}
          {canRetry ? (
            <button
              className="btn"
              disabled={busy !== null}
              onClick={() => void act('retry', () => api.retryFailed(id))}
            >
              {busy === 'retry' ? 'Retrying…' : `↻ Retry ${job.counts.failed} failed`}
            </button>
          ) : null}
        </div>
      </div>

      {job.state === 'failed' && job.error ? (
        <ErrorBanner>
          <strong>Job failed:</strong> {job.error}
        </ErrorBanner>
      ) : null}
      {actionError ? <ErrorBanner>{actionError}</ErrorBanner> : null}
      {loadError ? <ErrorBanner>{loadError}</ErrorBanner> : null}

      <div className="panel dashboard">
        <div className="dash-progress-head">
          <span className="dash-pct">{formatPercent(fraction)}</span>
          <span className="dim">
            {completed.toLocaleString()} of {units.toLocaleString()} units processed
          </span>
        </div>
        <ProgressBar counts={job.counts} total={units} large />
        <div className="chip-row dash-chips">
          <span className="chip">pending <strong>{job.counts.pending}</strong></span>
          <span className="chip chip-running">running <strong>{job.counts.running}</strong></span>
          <span className="chip chip-ok">done <strong>{job.counts.done}</strong></span>
          <span className={job.counts.failed > 0 ? 'chip chip-err' : 'chip'}>
            failed <strong>{job.counts.failed}</strong>
          </span>
          <span className="chip">skipped <strong>{job.counts.skipped}</strong></span>
        </div>
      </div>

      {job.state === 'done' ? (
        <div className="banner banner-ok done-banner">
          <span>
            <strong>Job complete.</strong>{' '}
            {totalWarnings > 0
              ? `${totalWarnings} warnings were recorded (${job.warningCounts.error} errors, ${job.warningCounts.warn} warnings, ${job.warningCounts.info} notes).`
              : 'No warnings recorded.'}
          </span>
          <span className="btn-row">
            <button className="btn btn-primary btn-sm" onClick={onOutput}>
              Browse output
            </button>
            {totalWarnings > 0 ? (
              <button className="btn btn-sm" onClick={onWarnings}>
                Review warnings
              </button>
            ) : null}
            <a className="btn btn-sm" href={urls.outputZip(id)}>
              ⬇ Download .zip
            </a>
          </span>
        </div>
      ) : null}

      <div className="two-col">
        <div className="panel ticker-panel">
          <div className="panel-head">
            <h2>Live warnings</h2>
            <button className="btn btn-ghost btn-sm" onClick={onWarnings}>
              View all ({totalWarnings})
            </button>
          </div>
          {ticker.length === 0 ? (
            <p className="dim small">
              {totalWarnings > 0
                ? 'Warnings recorded so far appear in the full list — new ones will stream here live.'
                : 'No warnings yet. Issues found during processing stream here live.'}
            </p>
          ) : (
            <ul className="ticker">
              {ticker.map((w, i) => (
                <li key={`${w.code}-${i}`} className="ticker-row">
                  <SeverityDot severity={w.severity} />
                  <span className="mono chip chip-code">{w.code}</span>
                  <span className="ticker-msg" title={`${w.subject}: ${w.message}`}>
                    {w.message}
                  </span>
                </li>
              ))}
            </ul>
          )}
        </div>

        <div className="panel">
          <div className="panel-head">
            <h2>Output</h2>
          </div>
          <p className="dim small">
            {job.state === 'done'
              ? 'All repaired files are in the output directory.'
              : 'Files appear in the output directory as units finish.'}
          </p>
          <div className="btn-row">
            <button className="btn btn-sm" onClick={onOutput}>
              Browse files
            </button>
            <a className="btn btn-sm" href={urls.outputZip(id)}>
              ⬇ Download all (.zip)
            </a>
            <a className="btn btn-sm" href={urls.warningsCsv(id)}>
              ⬇ Warnings .csv
            </a>
          </div>
        </div>
      </div>

      {job.counts.failed > 0 ? (
        <div className="panel">
          <div className="panel-head">
            <h2>Failed units</h2>
            {!showFailed ? (
              <button className="btn btn-ghost btn-sm" onClick={() => void loadFailedUnits()}>
                Show {job.counts.failed} failed
              </button>
            ) : (
              <button className="btn btn-ghost btn-sm" onClick={() => void loadFailedUnits()}>
                ↻ Refresh
              </button>
            )}
          </div>
          {showFailed ? (
            failedUnits === null ? (
              <Spinner label="Loading failed units…" />
            ) : failedUnits.length === 0 ? (
              <EmptyState title="No failed units" />
            ) : (
              <div className="table-wrap">
                <table className="data-table">
                  <thead>
                    <tr>
                      <th>Unit</th>
                      <th>Kind</th>
                      <th>Subject</th>
                      <th className="num">Attempts</th>
                      <th>Error</th>
                    </tr>
                  </thead>
                  <tbody>
                    {failedUnits.map((u) => (
                      <tr key={u.id}>
                        <td className="mono">#{u.id}</td>
                        <td>{u.kind}</td>
                        <td className="truncate mono small" title={u.subject}>
                          {u.subject}
                        </td>
                        <td className="num">{u.attempts}</td>
                        <td className="truncate err-text small" title={u.error}>
                          {u.error}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )
          ) : null}
        </div>
      ) : null}
    </section>
  );
}
