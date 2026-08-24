import { ReactNode } from 'react';
import { Counts, JobState, Severity } from '../api';

export function Spinner({ label }: { label?: string }) {
  return (
    <span className="spinner-wrap" role="status">
      <span className="spinner" aria-hidden="true" />
      {label ? <span className="spinner-label">{label}</span> : null}
    </span>
  );
}

export function StateBadge({ state, queued }: { state: JobState; queued?: boolean }) {
  return (
    <span className="badge-row">
      <span className={`state-badge state-${state}`}>
        {state === 'running' ? <span className="pulse-dot" aria-hidden="true" /> : null}
        {state}
      </span>
      {queued ? <span className="state-badge state-queued">queued</span> : null}
    </span>
  );
}

const SEVERITY_NAMES: Record<Severity, string> = { 0: 'info', 1: 'warn', 2: 'error' };

export function SeverityDot({ severity }: { severity: Severity }) {
  const name = SEVERITY_NAMES[severity] ?? 'info';
  return <span className={`sev-dot sev-${name}`} title={name} aria-label={name} />;
}

export function severityName(severity: Severity): string {
  return SEVERITY_NAMES[severity] ?? 'info';
}

/**
 * Stacked progress bar: done / skipped / failed segments over the total
 * number of units; the remainder of the track represents pending + running.
 */
export function ProgressBar({
  counts,
  total,
  large,
}: {
  counts: Counts;
  total: number;
  large?: boolean;
}) {
  const t = total > 0 ? total : counts.pending + counts.running + counts.done + counts.failed + counts.skipped;
  const pct = (n: number) => (t > 0 ? `${Math.min(100, (n / t) * 100)}%` : '0%');
  return (
    <div className={large ? 'progress progress-large' : 'progress'}>
      <div className="progress-seg seg-done" style={{ width: pct(counts.done) }} />
      <div className="progress-seg seg-skipped" style={{ width: pct(counts.skipped) }} />
      <div className="progress-seg seg-failed" style={{ width: pct(counts.failed) }} />
      <div className="progress-seg seg-running" style={{ width: pct(counts.running) }} />
    </div>
  );
}

export function completedOf(counts: Counts): number {
  return counts.done + counts.failed + counts.skipped;
}

export function ErrorBanner({ children }: { children: ReactNode }) {
  return <div className="banner banner-error">{children}</div>;
}

export function EmptyState({ title, children }: { title: string; children?: ReactNode }) {
  return (
    <div className="empty-state">
      <div className="empty-title">{title}</div>
      {children ? <div className="empty-body">{children}</div> : null}
    </div>
  );
}
