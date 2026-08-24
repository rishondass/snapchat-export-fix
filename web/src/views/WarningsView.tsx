import { useEffect, useState } from 'react';
import { api, errorMessage, Severity, urls, WarningsResult } from '../api';
import { EmptyState, ErrorBanner, SeverityDot, severityName, Spinner } from '../components/ui';

interface Props {
  jobId: number;
  onBack: () => void;
}

const PAGE_SIZE = 50;

export function WarningsView({ jobId, onBack }: Props) {
  const [code, setCode] = useState('');
  const [severity, setSeverity] = useState<Severity | null>(null);
  const [offset, setOffset] = useState(0);
  const [data, setData] = useState<WarningsResult | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  // Codes discovered across fetches; the API has no dedicated codes endpoint.
  const [knownCodes, setKnownCodes] = useState<string[]>([]);

  useEffect(() => {
    let alive = true;
    setLoading(true);
    setError(null);
    api
      .getWarnings(jobId, { code: code || undefined, severity, limit: PAGE_SIZE, offset })
      .then((res) => {
        if (!alive) return;
        setData(res);
        setKnownCodes((prev) => {
          const set = new Set(prev);
          for (const w of res.warnings) set.add(w.code);
          return [...set].sort();
        });
      })
      .catch((e: unknown) => {
        if (alive) setError(errorMessage(e));
      })
      .then(() => {
        if (alive) setLoading(false);
      });
    return () => {
      alive = false;
    };
  }, [jobId, code, severity, offset]);

  const total = data?.total ?? 0;
  const from = total === 0 ? 0 : offset + 1;
  const to = data ? offset + data.warnings.length : 0;

  return (
    <section>
      <div className="page-head">
        <div>
          <button className="btn btn-ghost btn-sm" onClick={onBack}>
            ← Job #{jobId}
          </button>
          <h1>Warnings</h1>
          <p className="page-sub">Everything snapfix noticed while repairing job #{jobId}.</p>
        </div>
        <a className="btn" href={urls.warningsCsv(jobId)}>
          ⬇ Download .csv
        </a>
      </div>

      <div className="panel filter-bar">
        <label className="inline-field">
          Code
          <select
            value={code}
            onChange={(e) => {
              setCode(e.target.value);
              setOffset(0);
            }}
          >
            <option value="">All codes</option>
            {knownCodes.map((c) => (
              <option key={c} value={c}>
                {c}
              </option>
            ))}
          </select>
        </label>
        <label className="inline-field">
          Severity
          <select
            value={severity === null ? '' : String(severity)}
            onChange={(e) => {
              setSeverity(e.target.value === '' ? null : (Number(e.target.value) as Severity));
              setOffset(0);
            }}
          >
            <option value="">All severities</option>
            <option value="0">Info</option>
            <option value="1">Warning</option>
            <option value="2">Error</option>
          </select>
        </label>
        <span className="dim small filter-count">
          {loading ? 'Loading…' : `${from}–${to} of ${total.toLocaleString()}`}
        </span>
      </div>

      {error ? <ErrorBanner>{error}</ErrorBanner> : null}

      {loading && !data ? (
        <div className="panel pad-lg center">
          <Spinner label="Loading warnings…" />
        </div>
      ) : data && data.warnings.length === 0 ? (
        <EmptyState title="No warnings match">
          {code || severity !== null ? (
            <p>Try clearing the filters above.</p>
          ) : (
            <p>This job produced no warnings — everything matched and converted cleanly.</p>
          )}
        </EmptyState>
      ) : data ? (
        <div className="panel table-wrap">
          <table className="data-table warnings-table">
            <thead>
              <tr>
                <th className="col-sev" />
                <th>Code</th>
                <th>Subject</th>
                <th>Message</th>
              </tr>
            </thead>
            <tbody>
              {data.warnings.map((w, i) => (
                <tr key={`${offset}-${i}`}>
                  <td className="col-sev">
                    <span title={severityName(w.severity)}>
                      <SeverityDot severity={w.severity} />
                    </span>
                  </td>
                  <td>
                    <span className="mono chip chip-code">{w.code}</span>
                  </td>
                  <td className="truncate mono small" title={w.subject}>
                    {w.subject}
                  </td>
                  <td className="warn-msg">{w.message}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : null}

      {data && total > PAGE_SIZE ? (
        <div className="pager">
          <button
            className="btn btn-ghost btn-sm"
            disabled={offset === 0 || loading}
            onClick={() => setOffset(Math.max(0, offset - PAGE_SIZE))}
          >
            ← Previous
          </button>
          <span className="dim small">
            Page {Math.floor(offset / PAGE_SIZE) + 1} of {Math.max(1, Math.ceil(total / PAGE_SIZE))}
          </span>
          <button
            className="btn btn-ghost btn-sm"
            disabled={offset + PAGE_SIZE >= total || loading}
            onClick={() => setOffset(offset + PAGE_SIZE)}
          >
            Next →
          </button>
        </div>
      ) : null}
    </section>
  );
}
