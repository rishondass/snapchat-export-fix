import { useCallback, useEffect, useState } from 'react';
import { api, BrowseEntry, BrowseResult, errorMessage } from '../api';
import { formatBytes } from '../format';
import { ErrorBanner, Spinner } from '../components/ui';

export interface SelectedSource {
  path: string;
  name: string;
  dir: boolean;
  looksLikeExport: boolean;
  /** True when the file was uploaded through the browser rather than server-browsed. */
  uploaded?: boolean;
}

interface Props {
  selected: SelectedSource[];
  onToggle: (entry: SelectedSource) => void;
}

function isSelectable(e: BrowseEntry): boolean {
  return e.dir || /\.zip$/i.test(e.name);
}

function parentOf(path: string): string {
  const norm = path.replace(/[\\/]+$/, '');
  const idx = Math.max(norm.lastIndexOf('\\'), norm.lastIndexOf('/'));
  if (idx <= 0) return '';
  const parent = norm.slice(0, idx);
  // Keep drive roots browsable on Windows ("C:" -> "C:\").
  if (/^[A-Za-z]:$/.test(parent)) return `${parent}\\`;
  return parent;
}

/** Server-side file browser for picking export zips and folders. */
export function SourceBrowser({ selected, onToggle }: Props) {
  const [path, setPath] = useState('');
  const [data, setData] = useState<BrowseResult | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(async (p: string) => {
    setLoading(true);
    setError(null);
    try {
      const res = await api.browse(p);
      setData(res);
      setPath(p);
    } catch (e) {
      setError(errorMessage(e));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void load('');
  }, [load]);

  const selectedPaths = new Set(selected.map((s) => s.path));
  const entries = data
    ? [...data.entries].sort((a, b) => Number(b.dir) - Number(a.dir) || a.name.localeCompare(b.name))
    : [];

  return (
    <div className="panel browser">
      <div className="browser-bar">
        <button
          className="btn btn-ghost btn-sm"
          onClick={() => void load('')}
          disabled={loading || path === ''}
          title="Back to the allowed roots"
        >
          Roots
        </button>
        <button
          className="btn btn-ghost btn-sm"
          onClick={() => void load(parentOf(path))}
          disabled={loading || path === ''}
          title="Up one level"
        >
          ↑ Up
        </button>
        <span className="browser-path mono" title={path || 'Allowed roots'}>
          {path || 'Allowed roots'}
        </span>
      </div>

      {error ? <ErrorBanner>{error}</ErrorBanner> : null}

      <div className="browser-list">
        {loading ? (
          <div className="pad-lg center">
            <Spinner label="Reading directory…" />
          </div>
        ) : entries.length === 0 ? (
          <div className="pad-lg center dim">This folder is empty.</div>
        ) : (
          entries.map((e) => {
            const selectable = isSelectable(e);
            const isSelected = selectedPaths.has(e.path);
            return (
              <div key={e.path} className={`browser-row${isSelected ? ' is-selected' : ''}`}>
                <label className={`browser-check${selectable ? '' : ' hidden-check'}`}>
                  <input
                    type="checkbox"
                    checked={isSelected}
                    disabled={!selectable}
                    onChange={() =>
                      onToggle({
                        path: e.path,
                        name: e.name,
                        dir: e.dir,
                        looksLikeExport: e.looksLikeExport,
                      })
                    }
                  />
                </label>
                {e.dir ? (
                  <button
                    className="browser-name browser-dir"
                    onClick={() => void load(e.path)}
                    title={e.path}
                  >
                    <span className="entry-icon" aria-hidden="true">
                      📁
                    </span>
                    {e.name}
                  </button>
                ) : (
                  <span className="browser-name" title={e.path}>
                    <span className="entry-icon" aria-hidden="true">
                      {/\.zip$/i.test(e.name) ? '🗜️' : '📄'}
                    </span>
                    {e.name}
                  </span>
                )}
                {e.looksLikeExport ? <span className="chip chip-export">Snapchat export</span> : null}
                <span className="browser-size dim">{e.dir ? '' : formatBytes(e.size)}</span>
              </div>
            );
          })
        )}
      </div>
    </div>
  );
}
