import { useEffect, useMemo, useState } from 'react';
import { api, errorMessage, OutputTree, urls } from '../api';
import { formatBytes } from '../format';
import { EmptyState, ErrorBanner, Spinner } from '../components/ui';

interface Props {
  jobId: number;
  onBack: () => void;
}

interface FolderRow {
  kind: 'folder';
  name: string;
  files: number;
  bytes: number;
}

interface FileRow {
  kind: 'file';
  name: string;
  path: string;
  bytes: number;
}

type Row = FolderRow | FileRow;

/** Browses the flat output file list as a virtual directory tree. */
export function OutputView({ jobId, onBack }: Props) {
  const [tree, setTree] = useState<OutputTree | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [prefix, setPrefix] = useState<string[]>([]);

  useEffect(() => {
    let alive = true;
    setTree(null);
    setError(null);
    setPrefix([]);
    api
      .getOutputTree(jobId)
      .then((t) => {
        if (alive) setTree(t);
      })
      .catch((e: unknown) => {
        if (alive) setError(errorMessage(e));
      });
    return () => {
      alive = false;
    };
  }, [jobId]);

  const files = useMemo(
    () =>
      (tree?.entries ?? [])
        .filter((e) => !e.dir)
        .map((e) => ({ ...e, segments: e.path.replace(/\\/g, '/').split('/').filter(Boolean) })),
    [tree],
  );

  const totalBytes = useMemo(() => files.reduce((sum, f) => sum + f.size, 0), [files]);

  const rows: Row[] = useMemo(() => {
    const folders = new Map<string, FolderRow>();
    const fileRows: FileRow[] = [];
    for (const f of files) {
      const segs = f.segments;
      if (segs.length < prefix.length + 1) continue;
      if (!prefix.every((p, i) => segs[i] === p)) continue;
      if (segs.length === prefix.length + 1) {
        fileRows.push({
          kind: 'file',
          name: segs[prefix.length] ?? '',
          path: f.path,
          bytes: f.size,
        });
      } else {
        const name = segs[prefix.length] ?? '';
        const existing = folders.get(name);
        if (existing) {
          existing.files += 1;
          existing.bytes += f.size;
        } else {
          folders.set(name, { kind: 'folder', name, files: 1, bytes: f.size });
        }
      }
    }
    const sortedFolders = [...folders.values()].sort((a, b) => a.name.localeCompare(b.name));
    fileRows.sort((a, b) => a.name.localeCompare(b.name));
    return [...sortedFolders, ...fileRows];
  }, [files, prefix]);

  return (
    <section>
      <div className="page-head">
        <div>
          <button className="btn btn-ghost btn-sm" onClick={onBack}>
            ← Job #{jobId}
          </button>
          <h1>Output</h1>
          <p className="page-sub">
            {tree ? (
              <>
                <span className="mono">{tree.root}</span> · {files.length.toLocaleString()} files ·{' '}
                {formatBytes(totalBytes)}
              </>
            ) : (
              'Repaired files produced by this job.'
            )}
          </p>
        </div>
        <a className="btn btn-primary" href={urls.outputZip(jobId)}>
          ⬇ Download all (.zip)
        </a>
      </div>

      {error ? <ErrorBanner>{error}</ErrorBanner> : null}

      {!tree && !error ? (
        <div className="panel pad-lg center">
          <Spinner label="Loading output tree…" />
        </div>
      ) : tree && files.length === 0 ? (
        <EmptyState title="No output files yet">
          <p>Files appear here as the job processes units. Start or resume the job first.</p>
        </EmptyState>
      ) : tree ? (
        <>
          <nav className="breadcrumb panel">
            <button
              className={prefix.length === 0 ? 'crumb crumb-current' : 'crumb'}
              onClick={() => setPrefix([])}
              disabled={prefix.length === 0}
            >
              output
            </button>
            {prefix.map((seg, i) => (
              <span key={`${seg}-${i}`} className="crumb-wrap">
                <span className="crumb-sep">/</span>
                <button
                  className={i === prefix.length - 1 ? 'crumb crumb-current' : 'crumb'}
                  onClick={() => setPrefix(prefix.slice(0, i + 1))}
                  disabled={i === prefix.length - 1}
                >
                  {seg}
                </button>
              </span>
            ))}
          </nav>

          <div className="panel table-wrap">
            <table className="data-table output-table">
              <thead>
                <tr>
                  <th>Name</th>
                  <th className="num">Size</th>
                  <th className="num" />
                </tr>
              </thead>
              <tbody>
                {rows.map((row) =>
                  row.kind === 'folder' ? (
                    <tr
                      key={`d-${row.name}`}
                      className="row-link"
                      onClick={() => setPrefix([...prefix, row.name])}
                    >
                      <td>
                        <span className="entry-icon" aria-hidden="true">
                          📁
                        </span>
                        <span className="folder-name">{row.name}</span>
                        <span className="dim small"> · {row.files.toLocaleString()} files</span>
                      </td>
                      <td className="num dim">{formatBytes(row.bytes)}</td>
                      <td className="num" />
                    </tr>
                  ) : (
                    <tr key={`f-${row.path}`}>
                      <td>
                        <span className="entry-icon" aria-hidden="true">
                          {/\.(mp4|mov|mkv|webm)$/i.test(row.name) ? '🎞️' : /\.(jpe?g|png|webp|heic)$/i.test(row.name) ? '🖼️' : '📄'}
                        </span>
                        <a
                          className="file-link"
                          href={urls.outputFile(jobId, row.path)}
                          target="_blank"
                          rel="noreferrer"
                          title={row.path}
                        >
                          {row.name}
                        </a>
                      </td>
                      <td className="num dim">{formatBytes(row.bytes)}</td>
                      <td className="num">
                        <a
                          className="btn btn-ghost btn-sm"
                          href={urls.outputFile(jobId, row.path)}
                          download={row.name}
                        >
                          ⬇
                        </a>
                      </td>
                    </tr>
                  ),
                )}
              </tbody>
            </table>
          </div>
        </>
      ) : null}
    </section>
  );
}
