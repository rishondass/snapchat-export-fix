// Typed API client for the snapfix Go backend.
// All endpoints return JSON; errors are non-2xx with {"error": "message"}.

export type JobState =
  | 'created'
  | 'planning'
  | 'ready'
  | 'running'
  | 'paused'
  | 'cancelled'
  | 'done'
  | 'failed';

export type CompressionLevel = 'lossless' | 'low' | 'medium' | 'high';
export type OverlayMode = 'burnin_keep_clean' | 'burnin_only' | 'clean_only';
export type FolderStructure = 'flat' | 'yyyy' | 'yyyy_mm';
export type HwAccel = 'auto' | 'none' | 'nvenc' | 'qsv' | 'vaapi' | 'amf' | 'videotoolbox';

export interface GpuInfo {
  vendor: string;
  encoder: string;
  sessions: number;
}

export interface SystemInfo {
  version: string;
  os: string;
  cores: number;
  tools: Record<string, string>;
  missingTools: string[];
  gpu: GpuInfo | null;
  outputDir: string;
  inputDir: string;
}

export interface BrowseEntry {
  name: string;
  path: string;
  dir: boolean;
  size: number;
  looksLikeExport: boolean;
}

export interface BrowseResult {
  path: string;
  entries: BrowseEntry[];
}

export interface JobOptions {
  outDir?: string;
  fallbackTz?: string;
  folderStructure?: FolderStructure;
  filenamePattern?: string;
  overlayMode?: OverlayMode;
  mergeSegments?: boolean;
  gapSeconds?: number;
  videoCompression?: CompressionLevel;
  imageCompression?: CompressionLevel;
  hwaccel?: HwAccel;
  workers?: number;
  gpuSessions?: number;
}

export interface Plan {
  entries: number;
  files: number;
  memories: number;
  matchSummary: string;
  degraded: boolean;
  segmentGroups: number;
  units: number;
  inputBytes: number;
}

export interface Counts {
  pending: number;
  running: number;
  done: number;
  failed: number;
  skipped: number;
}

export interface WarningCounts {
  info: number;
  warn: number;
  error: number;
}

export interface JobConfig {
  sources: string[];
  options: JobOptions;
}

export interface Job {
  id: number;
  createdAt: string;
  state: JobState;
  config: JobConfig;
  plan: Plan | null;
  error: string;
  counts: Counts;
  warningCounts: WarningCounts;
  queued: boolean;
}

export interface CreateJobResult {
  id: number;
  plan: Plan;
}

export interface Estimate {
  videoLevel: CompressionLevel;
  imageLevel: CompressionLevel;
  inputVideoBytes: number;
  inputImageBytes: number;
  projectedBytes: number;
  errorMarginPct: number;
  videoRatio: number;
  imageRatio: number;
  encodeMBPerSec: number;
  estimatedEncodeNs: number;
  videoSamples: number;
  imageSamples: number;
}

/** 0 = info, 1 = warn, 2 = error */
export type Severity = 0 | 1 | 2;

export interface JobWarning {
  code: string;
  severity: Severity;
  message: string;
  subject: string;
}

export interface WarningsResult {
  warnings: JobWarning[];
  total: number;
}

export interface Unit {
  id: number;
  kind: 'single' | 'group';
  subject: string;
  state: string;
  attempts: number;
  error: string;
  outputs: string[];
}

export interface UnitsResult {
  units: Unit[];
}

export interface OutputEntry {
  path: string;
  size: number;
  dir: boolean;
}

export interface OutputTree {
  root: string;
  entries: OutputEntry[];
}

export interface AppConfig {
  inputDir: string;
  outputDir: string;
  authEnabled: boolean;
}

export interface UploadCreateResult {
  id: string;
}

export interface UploadInfo {
  filename: string;
  size: number;
  receivedBytes: number;
}

export interface UploadCompleteResult {
  path: string;
}

export interface UploadChunkResult {
  /** True when the server accepted the chunk (HTTP 200), false on a 409 offset mismatch. */
  ok: boolean;
  /** Total bytes the server holds — on 409, resume by sending the next chunk from here. */
  receivedBytes: number;
}

// SSE event payloads from GET /api/jobs/{id}/events
export interface UnitEvent {
  id: number;
  state: string;
  subject: string;
}

export type JobEvent =
  | { type: 'progress'; jobId: number; data: Counts }
  | { type: 'unit'; jobId: number; data: UnitEvent }
  | { type: 'warning'; jobId: number; data: JobWarning }
  | { type: 'state'; jobId: number; data: { state: JobState } }
  | { type: 'done'; jobId: number };

export class ApiError extends Error {
  status: number;
  constructor(message: string, status: number) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
  }
}

export function errorMessage(e: unknown): string {
  if (e instanceof Error) return e.message;
  return String(e);
}

async function request<T>(url: string, init?: RequestInit): Promise<T> {
  let res: Response;
  try {
    res = await fetch(url, init);
  } catch {
    throw new ApiError('Cannot reach the snapfix server. Is it running?', 0);
  }
  if (!res.ok) {
    let msg = `Request failed (HTTP ${res.status})`;
    try {
      const body: unknown = await res.json();
      if (
        body !== null &&
        typeof body === 'object' &&
        'error' in body &&
        typeof (body as { error: unknown }).error === 'string'
      ) {
        msg = (body as { error: string }).error;
      }
    } catch {
      // non-JSON error body; keep the generic message
    }
    throw new ApiError(msg, res.status);
  }
  return (await res.json()) as T;
}

function post<T>(url: string, body?: unknown): Promise<T> {
  return request<T>(url, {
    method: 'POST',
    headers: body === undefined ? undefined : { 'Content-Type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
}

export const api = {
  getSystem(): Promise<SystemInfo> {
    return request<SystemInfo>('/api/system');
  },

  getConfig(): Promise<AppConfig> {
    return request<AppConfig>('/api/config');
  },

  /** Browse server-side files. Empty path lists the allowed roots. */
  browse(path: string): Promise<BrowseResult> {
    return request<BrowseResult>(`/api/sources/browse?path=${encodeURIComponent(path)}`);
  },

  /** Creates a job and runs planning synchronously (takes a few seconds). */
  createJob(sources: string[], options: JobOptions): Promise<CreateJobResult> {
    return post<CreateJobResult>('/api/jobs', { sources, options });
  },

  listJobs(): Promise<Job[]> {
    return request<Job[]>('/api/jobs');
  },

  getJob(id: number): Promise<Job> {
    return request<Job>(`/api/jobs/${id}`);
  },

  startJob(id: number): Promise<{ ok: boolean }> {
    return post<{ ok: boolean }>(`/api/jobs/${id}/start`);
  },

  pauseJob(id: number): Promise<{ ok: boolean }> {
    return post<{ ok: boolean }>(`/api/jobs/${id}/pause`);
  },

  cancelJob(id: number): Promise<{ ok: boolean }> {
    return post<{ ok: boolean }>(`/api/jobs/${id}/cancel`);
  },

  retryFailed(id: number): Promise<{ ok: boolean }> {
    return post<{ ok: boolean }>(`/api/jobs/${id}/retry-failed`);
  },

  /** Encodes real samples server-side; takes several seconds. */
  estimateJob(
    id: number,
    videoCompression: CompressionLevel,
    imageCompression: CompressionLevel,
  ): Promise<Estimate> {
    return post<Estimate>(`/api/jobs/${id}/estimate`, { videoCompression, imageCompression });
  },

  getWarnings(
    id: number,
    opts: { code?: string; severity?: Severity | null; limit: number; offset: number },
  ): Promise<WarningsResult> {
    const params = new URLSearchParams();
    if (opts.code) params.set('code', opts.code);
    if (opts.severity !== null && opts.severity !== undefined) {
      params.set('severity', String(opts.severity));
    }
    params.set('limit', String(opts.limit));
    params.set('offset', String(opts.offset));
    return request<WarningsResult>(`/api/jobs/${id}/warnings?${params.toString()}`);
  },

  getUnits(id: number, state?: string): Promise<UnitsResult> {
    const qs = state ? `?state=${encodeURIComponent(state)}` : '';
    return request<UnitsResult>(`/api/jobs/${id}/units${qs}`);
  },

  getOutputTree(id: number): Promise<OutputTree> {
    return request<OutputTree>(`/api/jobs/${id}/output/tree`);
  },

  /** Registers a resumable upload. Only .zip filenames are accepted (400 otherwise). */
  createUpload(filename: string, size: number): Promise<UploadCreateResult> {
    return post<UploadCreateResult>('/api/uploads', { filename, size });
  },

  getUpload(id: string): Promise<UploadInfo> {
    return request<UploadInfo>(`/api/uploads/${encodeURIComponent(id)}`);
  },

  /**
   * Sends one raw chunk at the given byte offset. Both 200 and 409 carry
   * {"receivedBytes": N}; a 409 means the offset didn't match what the server
   * has — resume from N. Any other status throws.
   */
  async uploadChunk(id: string, offset: number, chunk: Blob): Promise<UploadChunkResult> {
    let res: Response;
    try {
      res = await fetch(`/api/uploads/${encodeURIComponent(id)}/chunks/${offset}`, {
        method: 'PUT',
        body: chunk,
      });
    } catch {
      throw new ApiError('Network error while uploading chunk', 0);
    }
    if (res.status === 200 || res.status === 409) {
      const body = (await res.json()) as { receivedBytes: number };
      return { ok: res.status === 200, receivedBytes: body.receivedBytes };
    }
    let msg = `Chunk upload failed (HTTP ${res.status})`;
    try {
      const body: unknown = await res.json();
      if (
        body !== null &&
        typeof body === 'object' &&
        'error' in body &&
        typeof (body as { error: unknown }).error === 'string'
      ) {
        msg = (body as { error: string }).error;
      }
    } catch {
      // non-JSON body
    }
    throw new ApiError(msg, res.status);
  },

  completeUpload(id: string): Promise<UploadCompleteResult> {
    return post<UploadCompleteResult>(`/api/uploads/${encodeURIComponent(id)}/complete`);
  },
};

// URL builders for plain links (downloads, SSE).
export const urls = {
  jobEvents: (id: number) => `/api/jobs/${id}/events`,
  warningsCsv: (id: number) => `/api/jobs/${id}/warnings.csv`,
  outputZip: (id: number) => `/api/jobs/${id}/output.zip`,
  outputFile: (jobId: number, relPath: string) =>
    `/api/output/file?job=${jobId}&path=${encodeURIComponent(relPath)}`,
};
