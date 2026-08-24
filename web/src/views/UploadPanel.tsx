import { useEffect, useRef, useState } from 'react';
import { api, ApiError, errorMessage } from '../api';
import { formatBytes } from '../format';
import { SelectedSource } from './SourceBrowser';

const CHUNK_SIZE = 32 * 1024 * 1024; // 32 MiB (server caps at 64 MiB)
const MAX_CONCURRENT = 2; // parallel files; chunks within a file are sequential
const MAX_ATTEMPTS = 5;

type UploadStatus = 'queued' | 'starting' | 'uploading' | 'completing' | 'done' | 'error';

interface UploadItem {
  key: string;
  file: File;
  id: string | null;
  sentBytes: number;
  status: UploadStatus;
  error: string | null;
  path: string | null;
}

interface Props {
  onUploaded: (src: SelectedSource) => void;
  /** Reports how many uploads are queued or in flight (0 when idle). */
  onActiveChange: (active: number) => void;
}

function sleep(ms: number): Promise<void> {
  return new Promise((r) => setTimeout(r, ms));
}

function statusText(it: UploadItem): string {
  switch (it.status) {
    case 'queued':
      return 'Queued';
    case 'starting':
      return 'Starting…';
    case 'uploading': {
      const pct = it.file.size > 0 ? Math.floor((it.sentBytes / it.file.size) * 100) : 100;
      return `${formatBytes(it.sentBytes)} of ${formatBytes(it.file.size)} · ${pct}%`;
    }
    case 'completing':
      return 'Finalizing…';
    case 'done':
      return 'Done · added to sources';
    case 'error':
      return 'Failed';
  }
}

export function UploadPanel({ onUploaded, onActiveChange }: Props) {
  const [items, setItems] = useState<UploadItem[]>([]);
  const [dragOver, setDragOver] = useState(false);
  const [notice, setNotice] = useState<string | null>(null);
  const inputRef = useRef<HTMLInputElement>(null);

  // Simple semaphore for MAX_CONCURRENT parallel file uploads.
  const runningRef = useRef(0);
  const waitersRef = useRef<(() => void)[]>([]);
  // Keys that already have an upload loop, so re-adding the same file is a no-op.
  const startedRef = useRef(new Set<string>());
  const onUploadedRef = useRef(onUploaded);
  onUploadedRef.current = onUploaded;
  const onActiveChangeRef = useRef(onActiveChange);
  onActiveChangeRef.current = onActiveChange;

  const active = items.filter(
    (i) =>
      i.status === 'queued' ||
      i.status === 'starting' ||
      i.status === 'uploading' ||
      i.status === 'completing',
  ).length;

  useEffect(() => {
    onActiveChangeRef.current(active);
  }, [active]);

  const update = (key: string, patch: Partial<UploadItem>) => {
    setItems((prev) => prev.map((i) => (i.key === key ? { ...i, ...patch } : i)));
  };

  const acquire = () =>
    new Promise<void>((resolve) => {
      if (runningRef.current < MAX_CONCURRENT) {
        runningRef.current += 1;
        resolve();
      } else {
        waitersRef.current.push(() => {
          runningRef.current += 1;
          resolve();
        });
      }
    });

  const release = () => {
    runningRef.current -= 1;
    const next = waitersRef.current.shift();
    if (next) next();
  };

  const runUpload = async (key: string, file: File, existingId: string | null) => {
    update(key, { status: 'queued', error: null });
    await acquire();
    try {
      update(key, { status: 'starting' });

      let id = existingId;
      let offset = 0;
      if (id) {
        // Resuming after an error (or lost response): ask the server where it is.
        try {
          offset = (await api.getUpload(id)).receivedBytes;
        } catch (e) {
          if (e instanceof ApiError && e.status === 404) {
            id = null; // upload evaporated server-side; start over
          } else {
            throw e;
          }
        }
      }
      if (!id) {
        id = (await api.createUpload(file.name, file.size)).id;
        offset = 0;
        update(key, { id });
      }

      update(key, { status: 'uploading', sentBytes: offset });

      let attempts = 0; // consecutive network failures at the current offset
      let stalls = 0; // consecutive rounds where the server offset didn't advance
      while (offset < file.size) {
        const chunk = file.slice(offset, Math.min(offset + CHUNK_SIZE, file.size));
        let receivedBytes: number;
        try {
          receivedBytes = (await api.uploadChunk(id, offset, chunk)).receivedBytes;
        } catch (e) {
          const transient =
            e instanceof ApiError && (e.status === 0 || e.status >= 500);
          if (!transient) {
            throw e; // hard server rejection (4xx other than the 409 offset dance)
          }
          attempts += 1;
          if (attempts >= MAX_ATTEMPTS) throw e;
          await sleep(400 * attempts); // short backoff, retry the same offset
          continue;
        }
        attempts = 0;
        // 200: receivedBytes advanced past our chunk. 409: the server tells us
        // its true offset — continue from there (tab-reload / lost-response
        // recovery). Guard against a pathological non-advancing loop.
        if (receivedBytes <= offset) {
          stalls += 1;
          if (stalls >= MAX_ATTEMPTS) {
            throw new ApiError('Upload is not making progress; the server keeps rejecting the offset.', 409);
          }
        } else {
          stalls = 0;
        }
        offset = Math.max(receivedBytes, 0);
        update(key, { sentBytes: Math.min(offset, file.size) });
      }

      update(key, { status: 'completing', sentBytes: file.size });
      const done = await api.completeUpload(id);
      update(key, { status: 'done', path: done.path });
      onUploadedRef.current({
        path: done.path,
        name: file.name,
        dir: false,
        looksLikeExport: true,
        uploaded: true,
      });
    } catch (e) {
      update(key, { status: 'error', error: errorMessage(e) });
    } finally {
      release();
    }
  };

  const addFiles = (list: ArrayLike<File>) => {
    const files = Array.from(list);
    const zips = files.filter((f) => /\.zip$/i.test(f.name));
    const skipped = files.length - zips.length;
    setNotice(
      skipped > 0 ? `${skipped} file${skipped === 1 ? '' : 's'} skipped — only .zip files are accepted.` : null,
    );
    const fresh: UploadItem[] = [];
    for (const f of zips) {
      const key = `${f.name}:${f.size}:${f.lastModified}`;
      if (startedRef.current.has(key)) continue;
      startedRef.current.add(key);
      fresh.push({
        key,
        file: f,
        id: null,
        sentBytes: 0,
        status: 'queued',
        error: null,
        path: null,
      });
    }
    if (fresh.length === 0) return;
    setItems((prev) => [...prev, ...fresh]);
    for (const it of fresh) void runUpload(it.key, it.file, null);
  };

  return (
    <div className="upload-panel">
      <div className="banner banner-warn upload-warn">
        For exports over ~50 GB, prefer dropping the zips into the server’s input folder —
        uploads through the browser are slower.
      </div>

      <div
        className={dragOver ? 'dropzone dropzone-drag' : 'dropzone'}
        role="button"
        tabIndex={0}
        onClick={() => inputRef.current?.click()}
        onKeyDown={(e) => {
          if (e.key === 'Enter' || e.key === ' ') {
            e.preventDefault();
            inputRef.current?.click();
          }
        }}
        onDragOver={(e) => {
          e.preventDefault();
          setDragOver(true);
        }}
        onDragLeave={() => setDragOver(false)}
        onDrop={(e) => {
          e.preventDefault();
          setDragOver(false);
          addFiles(e.dataTransfer.files);
        }}
      >
        <div className="dropzone-title">Drop Snapchat export .zip files here</div>
        <div className="small">
          or click to browse — files upload two at a time in 32 MiB chunks, and interrupted
          uploads resume automatically
        </div>
      </div>
      <input
        ref={inputRef}
        type="file"
        multiple
        accept=".zip"
        hidden
        onChange={(e) => {
          if (e.target.files) addFiles(e.target.files);
          e.target.value = '';
        }}
      />

      {notice ? <p className="dim small">{notice}</p> : null}

      {items.length > 0 ? (
        <div className="upload-list">
          {items.map((it) => {
            const pct =
              it.status === 'done' || it.status === 'completing'
                ? 100
                : it.file.size > 0
                  ? Math.min(100, (it.sentBytes / it.file.size) * 100)
                  : 100;
            return (
              <div key={it.key} className="upload-row">
                <div className="upload-row-head">
                  <span className="entry-icon" aria-hidden="true">
                    🗜️
                  </span>
                  <span className="upload-name" title={it.file.name}>
                    {it.file.name}
                  </span>
                  <span className={it.status === 'error' ? 'upload-status err-text' : 'upload-status'}>
                    {statusText(it)}
                  </span>
                  {it.status === 'error' ? (
                    <button
                      className="btn btn-sm"
                      onClick={() => void runUpload(it.key, it.file, it.id)}
                    >
                      ↻ Retry
                    </button>
                  ) : null}
                </div>
                <div className="progress">
                  <div
                    className={it.status === 'error' ? 'progress-seg seg-failed' : 'progress-seg seg-done'}
                    style={{ width: `${pct}%` }}
                  />
                </div>
                {it.status === 'error' && it.error ? (
                  <div className="err-text small">{it.error}</div>
                ) : null}
                {it.status === 'done' && it.path ? (
                  <div className="upload-path mono dim" title={it.path}>
                    {it.path}
                  </div>
                ) : null}
              </div>
            );
          })}
        </div>
      ) : null}
    </div>
  );
}
