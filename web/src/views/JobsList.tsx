import { useCallback, useEffect, useState } from 'react';
import { api, errorMessage, Job } from '../api';
import { formatBytes, formatDate } from '../format';
import { useSSE } from '../hooks/useSSE';
import { completedOf, EmptyState, ErrorBanner, ProgressBar, Spinner, StateBadge } from '../components/ui';

interface Props {
  onOpenJob: (id: number) => void;
  onNewJob: () => void;
}

export function JobsList({ onOpenJob, onNewJob }: Props) {
  const [jobs, setJobs] = useState<Job[] | null>(null);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      setJobs(await api.listJobs());
      setError(null);
    } catch (e) {
      setError(errorMessage(e));
    }
  }, []);

  useEffect(() => {
    void load();
    const t = setInterval(() => void load(), 5000);
    return () => clearInterval(t);
  }, [load]);

  // Live-update the running job (if any) via SSE between polls.
  const runningJob = jobs?.find((j) => j.state === 'running') ?? null;
  useSSE(runningJob ? runningJob.id : null, (ev) => {
    if (ev.type === 'progress') {
      setJobs((prev) =>
        prev ? prev.map((j) => (j.id === ev.jobId ? { ...j, counts: ev.data } : j)) : prev,
      );
    } else if (ev.type === 'state' || ev.type === 'done') {
      void load();
    }
  });

  return (
    <section>
      <div className="page-head">
        <div>
          <h1>Jobs</h1>
          <p className="page-sub">Each job repairs one or more Snapchat Memories exports.</p>
        </div>
        <button className="btn btn-primary" onClick={onNewJob}>
          + New job
        </button>
      </div>

      {error ? <ErrorBanner>{error}</ErrorBanner> : null}

      {jobs === null && !error ? (
        <div className="panel pad-lg center">
          <Spinner label="Loading jobs…" />
        </div>
      ) : jobs !== null && jobs.length === 0 ? (
        <EmptyState title="No jobs yet">
          <p>
            snapfix repairs Snapchat “Download My Data” exports: it restores dates and GPS
            metadata, merges long recordings that were chopped into ~10-second clips, and
            burns caption overlays back into your snaps.
          </p>
          <p>Create your first job to scan an export and see what it finds.</p>
          <button className="btn btn-primary" onClick={onNewJob}>
            + New job
          </button>
        </EmptyState>
      ) : jobs !== null ? (
        <div className="panel table-wrap">
          <table className="data-table jobs-table">
            <thead>
              <tr>
                <th>Job</th>
                <th>Created</th>
                <th>State</th>
                <th className="col-progress">Progress</th>
                <th className="num">Input size</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {jobs.map((job) => {
                const units = job.plan?.units ?? 0;
                const done = completedOf(job.counts);
                return (
                  <tr key={job.id} className="row-link" onClick={() => onOpenJob(job.id)}>
                    <td className="mono">#{job.id}</td>
                    <td className="dim">{formatDate(job.createdAt)}</td>
                    <td>
                      <StateBadge state={job.state} queued={job.queued} />
                    </td>
                    <td className="col-progress">
                      <div className="progress-cell">
                        <ProgressBar counts={job.counts} total={units} />
                        <span className="progress-text dim">
                          {units > 0 ? `${done}/${units}` : '—'}
                        </span>
                      </div>
                    </td>
                    <td className="num dim">{job.plan ? formatBytes(job.plan.inputBytes) : '—'}</td>
                    <td className="num">
                      <button
                        className="btn btn-ghost btn-sm"
                        onClick={(e) => {
                          e.stopPropagation();
                          onOpenJob(job.id);
                        }}
                      >
                        Open
                      </button>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      ) : null}
    </section>
  );
}
