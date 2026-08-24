import { useEffect, useMemo, useState } from 'react';
import {
  api,
  CompressionLevel,
  errorMessage,
  FolderStructure,
  JobOptions,
  OverlayMode,
  Plan,
  SystemInfo,
} from '../api';
import { formatBytes, formatDurationNs } from '../format';
import { useDraftJob, sourcesKeyOf } from '../hooks/useDraftJob';
import { useEstimate } from '../hooks/useEstimate';
import { ErrorBanner, Spinner } from '../components/ui';
import { SelectedSource, SourceBrowser } from './SourceBrowser';
import { UploadPanel } from './UploadPanel';

interface Props {
  system: SystemInfo | null;
  onCancel: () => void;
  onOpenJob: (id: number) => void;
}

const LEVELS: CompressionLevel[] = ['lossless', 'low', 'medium', 'high'];
const LEVEL_LABELS: Record<CompressionLevel, string> = {
  lossless: 'Lossless',
  low: 'Low',
  medium: 'Medium',
  high: 'High',
};

interface WizardOptions {
  overlayMode: OverlayMode;
  mergeSegments: boolean;
  gapSeconds: number;
  folderStructure: FolderStructure;
  fallbackTz: string;
  videoCompression: CompressionLevel;
  imageCompression: CompressionLevel;
}

const DEFAULT_OPTIONS: WizardOptions = {
  overlayMode: 'burnin_keep_clean',
  mergeSegments: true,
  gapSeconds: 10,
  folderStructure: 'yyyy_mm',
  fallbackTz: 'UTC',
  videoCompression: 'lossless',
  imageCompression: 'lossless',
};

function toJobOptions(o: WizardOptions): JobOptions {
  // Fixed key order so option sets can be compared via JSON.stringify.
  return {
    fallbackTz: o.fallbackTz.trim() || 'UTC',
    folderStructure: o.folderStructure,
    overlayMode: o.overlayMode,
    mergeSegments: o.mergeSegments,
    gapSeconds: o.gapSeconds,
    videoCompression: o.videoCompression,
    imageCompression: o.imageCompression,
  };
}

const OVERLAY_CHOICES: { value: OverlayMode; title: string; desc: string }[] = [
  {
    value: 'burnin_keep_clean',
    title: 'Burn in + keep clean',
    desc: 'Render captions onto the media and also keep a caption-free copy. Two files per captioned snap.',
  },
  {
    value: 'burnin_only',
    title: 'Burn in only',
    desc: 'Render captions onto the media. Only the captioned version is kept.',
  },
  {
    value: 'clean_only',
    title: 'Clean only',
    desc: 'Ignore caption overlays entirely and keep just the original media.',
  },
];

const FOLDER_CHOICES: { value: FolderStructure; label: string }[] = [
  { value: 'flat', label: 'Flat — everything in one folder' },
  { value: 'yyyy', label: 'By year — 2023/…' },
  { value: 'yyyy_mm', label: 'By year and month — 2023/04/…' },
];

function gpuLabel(vendor: string): string {
  switch (vendor) {
    case 'nvenc':
      return 'NVIDIA NVENC';
    case 'qsv':
      return 'Intel QSV';
    case 'vaapi':
      return 'VA-API';
    case 'amf':
      return 'AMD AMF';
    case 'videotoolbox':
      return 'Apple VideoToolbox';
    default:
      return vendor.toUpperCase();
  }
}

function MatchSummaryChips({ summary }: { summary: string }) {
  const parts = summary.split(/\s+/).filter(Boolean);
  const parsed = parts.map((p) => {
    const eq = p.indexOf('=');
    return eq > 0 ? { key: p.slice(0, eq), value: p.slice(eq + 1) } : null;
  });
  if (parsed.some((p) => p === null)) {
    return <span className="mono dim">{summary}</span>;
  }
  return (
    <span className="chip-row">
      {parsed.map((p) => {
        if (!p) return null;
        const bad = (p.key === 'unmatched' || p.key === 'ambiguous') && p.value !== '0';
        return (
          <span key={p.key} className={`chip${bad ? ' chip-warn' : ''}`}>
            {p.key} <strong>{p.value}</strong>
          </span>
        );
      })}
    </span>
  );
}

function PlanCard({ plan }: { plan: Plan }) {
  return (
    <div className="panel plan-card">
      <div className="plan-grid">
        <div className="plan-stat">
          <span className="plan-num">{plan.entries.toLocaleString()}</span>
          <span className="plan-label">entries</span>
        </div>
        <div className="plan-stat">
          <span className="plan-num">{plan.files.toLocaleString()}</span>
          <span className="plan-label">files</span>
        </div>
        <div className="plan-stat">
          <span className="plan-num">{plan.memories.toLocaleString()}</span>
          <span className="plan-label">memories</span>
        </div>
        <div className="plan-stat">
          <span className="plan-num">{plan.segmentGroups.toLocaleString()}</span>
          <span className="plan-label">multi-snap groups</span>
        </div>
        <div className="plan-stat">
          <span className="plan-num">{plan.units.toLocaleString()}</span>
          <span className="plan-label">work units</span>
        </div>
        <div className="plan-stat">
          <span className="plan-num">{formatBytes(plan.inputBytes)}</span>
          <span className="plan-label">input size</span>
        </div>
      </div>
      <div className="plan-match">
        <span className="dim">Metadata matching: </span>
        <MatchSummaryChips summary={plan.matchSummary} />
      </div>
      {plan.degraded ? (
        <div className="banner banner-warn">
          Degraded matching — the export’s <span className="mono">memories_history.json</span>{' '}
          could not be fully used. Timestamps and GPS for some files may be inferred or missing;
          check the warnings after the run.
        </div>
      ) : null}
    </div>
  );
}

function CompressionSlider({
  label,
  value,
  onChange,
}: {
  label: string;
  value: CompressionLevel;
  onChange: (v: CompressionLevel) => void;
}) {
  const idx = LEVELS.indexOf(value);
  return (
    <div className="slider-block">
      <div className="slider-head">
        <span>{label}</span>
        <span className="slider-value">{LEVEL_LABELS[value]}</span>
      </div>
      <input
        type="range"
        min={0}
        max={3}
        step={1}
        value={idx < 0 ? 0 : idx}
        onChange={(e) => {
          const level = LEVELS[Number(e.target.value)];
          if (level) onChange(level);
        }}
        aria-label={label}
      />
      <div className="slider-ticks">
        {LEVELS.map((l) => (
          <span key={l} className={l === value ? 'tick tick-active' : 'tick'}>
            {LEVEL_LABELS[l]}
          </span>
        ))}
      </div>
    </div>
  );
}

function EstimatePanel({
  jobId,
  plan,
  video,
  image,
}: {
  jobId: number | null;
  plan: Plan | null;
  video: CompressionLevel;
  image: CompressionLevel;
}) {
  const { estimate, loading, error, lossless } = useEstimate(jobId, video, image);

  let body;
  if (jobId === null) {
    body = <span className="dim">Size estimates appear once the scan completes.</span>;
  } else if (lossless) {
    body = (
      <>
        <div className="estimate-line">
          <strong>{plan ? formatBytes(plan.inputBytes) : '—'}</strong>
          <span className="arrow">→</span>
          <strong>≈ {plan ? formatBytes(plan.inputBytes) : 'input size'}</strong>
          <span className="dim"> · no re-encoding</span>
        </div>
        <div className="dim small">
          Lossless is instant: streams are copied bit-for-bit while metadata is fixed — no
          quality loss and no encode time.
        </div>
      </>
    );
  } else if (loading) {
    body = (
      <Spinner label="Measuring on your media… (encoding short samples, this takes a few seconds)" />
    );
  } else if (error) {
    body = <span className="err-text">Estimate failed: {error}</span>;
  } else if (estimate) {
    const input = estimate.inputVideoBytes + estimate.inputImageBytes;
    const savings = input > 0 ? (1 - estimate.projectedBytes / input) * 100 : 0;
    const savingsText =
      savings >= 0 ? `−${savings.toFixed(0)}%` : `+${Math.abs(savings).toFixed(0)}%`;
    body = (
      <>
        <div className="estimate-line">
          <strong>{formatBytes(input)}</strong>
          <span className="arrow">→</span>
          <strong>{formatBytes(estimate.projectedBytes)}</strong>
          <span className="estimate-savings">
            ({savingsText} ±{estimate.errorMarginPct.toFixed(1)}%)
          </span>
          <span className="dim"> · est. encode time ~{formatDurationNs(estimate.estimatedEncodeNs)}</span>
        </div>
        <div className="dim small">
          Measured on {estimate.videoSamples} video and {estimate.imageSamples} image samples at ~
          {estimate.encodeMBPerSec.toFixed(1)} MB/s. Lossless positions skip encoding entirely.
        </div>
      </>
    );
  } else {
    body = <span className="dim">Move a slider to measure projected size.</span>;
  }

  return <div className="estimate-panel">{body}</div>;
}

export function NewJobWizard({ system, onCancel, onOpenJob }: Props) {
  const [step, setStep] = useState<1 | 2 | 3>(1);
  const [sources, setSources] = useState<SelectedSource[]>([]);
  const [opts, setOpts] = useState<WizardOptions>(DEFAULT_OPTIONS);
  const [starting, setStarting] = useState(false);
  const [startError, setStartError] = useState<string | null>(null);
  const [srcTab, setSrcTab] = useState<'browse' | 'upload'>('browse');
  const [uploadsActive, setUploadsActive] = useState(0);

  const { draft, planning, error: planError, createDraft, ensureFinalJob } = useDraftJob();

  const sourcePaths = useMemo(() => sources.map((s) => s.path), [sources]);
  const srcKey = sourcesKeyOf(sourcePaths);

  // Create (or re-create) the draft job whenever the Options step is active
  // and anything that affects planning changed: the sources, mergeSegments or
  // gapSeconds. Superseded draft jobs are simply abandoned (they stay "ready").
  useEffect(() => {
    if (step < 2 || sourcePaths.length === 0) return;
    const needsFresh =
      !draft ||
      draft.sourcesKey !== srcKey ||
      draft.options.mergeSegments !== opts.mergeSegments ||
      draft.options.gapSeconds !== opts.gapSeconds;
    if (!needsFresh || planning) return;
    const delay = draft ? 500 : 0; // debounce gap-seconds typing
    const t = setTimeout(() => {
      void createDraft(sourcePaths, toJobOptions(opts));
    }, delay);
    return () => clearTimeout(t);
  }, [step, srcKey, sourcePaths, opts, draft, planning, createDraft]);

  const toggleSource = (entry: SelectedSource) => {
    setSources((prev) =>
      prev.some((s) => s.path === entry.path)
        ? prev.filter((s) => s.path !== entry.path)
        : [...prev, entry],
    );
  };

  const addUploadedSource = (src: SelectedSource) => {
    setSources((prev) => (prev.some((s) => s.path === src.path) ? prev : [...prev, src]));
  };

  const set = <K extends keyof WizardOptions>(key: K, value: WizardOptions[K]) => {
    setOpts((prev) => ({ ...prev, [key]: value }));
  };

  const handleStart = async () => {
    setStarting(true);
    setStartError(null);
    try {
      const id = await ensureFinalJob(sourcePaths, toJobOptions(opts));
      if (id === null) return; // creation error is surfaced via planError
      await api.startJob(id);
      onOpenJob(id);
    } catch (e) {
      setStartError(errorMessage(e));
    } finally {
      setStarting(false);
    }
  };

  const steps = ['Sources', 'Options', 'Review & start'];

  return (
    <section>
      <div className="page-head">
        <div>
          <h1>New job</h1>
          <p className="page-sub">Repair one or more Snapchat Memories exports.</p>
        </div>
        <button className="btn btn-ghost" onClick={onCancel}>
          Cancel
        </button>
      </div>

      <ol className="stepper">
        {steps.map((label, i) => {
          const n = (i + 1) as 1 | 2 | 3;
          const cls = n === step ? 'step step-active' : n < step ? 'step step-done' : 'step';
          return (
            <li key={label} className={cls}>
              <span className="step-num">{n < step ? '✓' : n}</span>
              {label}
            </li>
          );
        })}
      </ol>

      {step === 1 ? (
        <div className="wizard-body">
          <p className="dim">
            Pick your Snapchat export — the <span className="mono">.zip</span> files from
            “Download My Data”, or a folder you already extracted. Large exports are split into
            several zips; select all of them.
          </p>

          <div className="tabs" role="tablist">
            <button
              role="tab"
              aria-selected={srcTab === 'browse'}
              className={srcTab === 'browse' ? 'tab tab-active' : 'tab'}
              onClick={() => setSrcTab('browse')}
            >
              Browse server
            </button>
            <button
              role="tab"
              aria-selected={srcTab === 'upload'}
              className={srcTab === 'upload' ? 'tab tab-active' : 'tab'}
              onClick={() => setSrcTab('upload')}
            >
              Upload zips{uploadsActive > 0 ? ` (${uploadsActive})` : ''}
            </button>
          </div>

          {/* Both panels stay mounted so running uploads and the browse
              location survive tab switches. */}
          <div hidden={srcTab !== 'browse'}>
            <SourceBrowser selected={sources} onToggle={toggleSource} />
          </div>
          <div hidden={srcTab !== 'upload'}>
            <UploadPanel onUploaded={addUploadedSource} onActiveChange={setUploadsActive} />
          </div>

          {sources.length > 0 ? (
            <div className="panel selected-panel">
              <div className="selected-head">
                Selected sources <span className="chip">{sources.length}</span>
              </div>
              {sources.map((s) => (
                <div key={s.path} className="selected-row">
                  <span className="entry-icon" aria-hidden="true">
                    {s.dir ? '📁' : '🗜️'}
                  </span>
                  <span className="mono selected-path" title={s.path}>
                    {s.path}
                  </span>
                  {s.uploaded ? (
                    <span className="chip chip-export">Uploaded</span>
                  ) : s.looksLikeExport ? (
                    <span className="chip chip-export">Snapchat export</span>
                  ) : null}
                  <button className="btn btn-ghost btn-sm" onClick={() => toggleSource(s)}>
                    Remove
                  </button>
                </div>
              ))}
            </div>
          ) : (
            <p className="dim small">Nothing selected yet — tick a zip or folder above.</p>
          )}

          <div className="wizard-nav">
            <span className="dim small">
              {uploadsActive > 0
                ? `Waiting for ${uploadsActive} upload${uploadsActive === 1 ? '' : 's'} to finish…`
                : ''}
            </span>
            <button
              className="btn btn-primary"
              disabled={sources.length === 0 || uploadsActive > 0}
              onClick={() => setStep(2)}
            >
              Next: Options
            </button>
          </div>
        </div>
      ) : null}

      {step === 2 ? (
        <div className="wizard-body">
          {planning ? (
            <div className="panel pad-lg center">
              <Spinner label="Scanning export and planning the job… (a few seconds)" />
            </div>
          ) : planError ? (
            <ErrorBanner>
              Planning failed: {planError}{' '}
              <button className="btn btn-ghost btn-sm" onClick={() => setStep(1)}>
                Back to sources
              </button>
            </ErrorBanner>
          ) : draft ? (
            <PlanCard plan={draft.plan} />
          ) : null}

          <div className="panel options-panel">
            <h2>Captions &amp; overlays</h2>
            <p className="dim small">
              Snapchat stores captions as separate transparent PNGs next to the media.
            </p>
            <div className="radio-cards">
              {OVERLAY_CHOICES.map((c) => (
                <label
                  key={c.value}
                  className={`radio-card${opts.overlayMode === c.value ? ' is-checked' : ''}`}
                >
                  <input
                    type="radio"
                    name="overlayMode"
                    value={c.value}
                    checked={opts.overlayMode === c.value}
                    onChange={() => set('overlayMode', c.value)}
                  />
                  <span className="radio-title">{c.title}</span>
                  <span className="radio-desc">{c.desc}</span>
                </label>
              ))}
            </div>

            <h2>Segments</h2>
            <p className="dim small">
              Long recordings arrive chopped into ~10-second clips. Merging stitches each group
              back into one continuous video.
            </p>
            <div className="field-row">
              <label className="switch-label">
                <input
                  type="checkbox"
                  checked={opts.mergeSegments}
                  onChange={(e) => set('mergeSegments', e.target.checked)}
                />
                Merge multi-snap segments
              </label>
              <label className="inline-field">
                Max gap between clips
                <input
                  type="number"
                  min={1}
                  max={600}
                  value={opts.gapSeconds}
                  disabled={!opts.mergeSegments}
                  onChange={(e) => {
                    const v = Number(e.target.value);
                    if (Number.isFinite(v) && v >= 1) set('gapSeconds', Math.floor(v));
                  }}
                />
                seconds
              </label>
            </div>
            <p className="dim small">
              Changing these re-scans the plan (group counts depend on them).
            </p>

            <h2>Organization</h2>
            <div className="field-row">
              <label className="inline-field">
                Folder structure
                <select
                  value={opts.folderStructure}
                  onChange={(e) => set('folderStructure', e.target.value as FolderStructure)}
                >
                  {FOLDER_CHOICES.map((f) => (
                    <option key={f.value} value={f.value}>
                      {f.label}
                    </option>
                  ))}
                </select>
              </label>
              <label className="inline-field">
                Fallback timezone
                <input
                  type="text"
                  value={opts.fallbackTz}
                  placeholder="UTC"
                  onChange={(e) => set('fallbackTz', e.target.value)}
                />
              </label>
            </div>
            <p className="dim small">
              IANA name such as <span className="mono">Europe/Berlin</span> — used for files whose
              timezone can’t be determined from the export.
            </p>

            <h2>Compression</h2>
            <div className="gpu-note">
              {system?.gpu ? (
                <span className="chip chip-gpu">
                  Hardware encoding: {gpuLabel(system.gpu.vendor)}{' '}
                  <span className="dim">({system.gpu.encoder})</span>
                </span>
              ) : (
                <span className="chip">Software encoding (CPU)</span>
              )}
            </div>
            <div className="sliders">
              <CompressionSlider
                label="Video compression"
                value={opts.videoCompression}
                onChange={(v) => set('videoCompression', v)}
              />
              <CompressionSlider
                label="Image compression"
                value={opts.imageCompression}
                onChange={(v) => set('imageCompression', v)}
              />
            </div>
            <EstimatePanel
              jobId={draft && !planning ? draft.id : null}
              plan={draft?.plan ?? null}
              video={opts.videoCompression}
              image={opts.imageCompression}
            />
          </div>

          <div className="wizard-nav">
            <button className="btn btn-ghost" onClick={() => setStep(1)}>
              ← Back
            </button>
            <button
              className="btn btn-primary"
              disabled={planning || !draft}
              onClick={() => setStep(3)}
            >
              Next: Review
            </button>
          </div>
        </div>
      ) : null}

      {step === 3 ? (
        <div className="wizard-body">
          {draft ? <PlanCard plan={draft.plan} /> : null}

          <div className="panel review-panel">
            <h2>Summary</h2>
            <dl className="review-list">
              <dt>Sources</dt>
              <dd>
                {sources.map((s) => (
                  <div key={s.path} className="mono small">
                    {s.path}
                  </div>
                ))}
              </dd>
              <dt>Captions</dt>
              <dd>{OVERLAY_CHOICES.find((c) => c.value === opts.overlayMode)?.title}</dd>
              <dt>Segment merging</dt>
              <dd>
                {opts.mergeSegments ? `On — merge clips up to ${opts.gapSeconds}s apart` : 'Off'}
              </dd>
              <dt>Folder structure</dt>
              <dd>{FOLDER_CHOICES.find((f) => f.value === opts.folderStructure)?.label}</dd>
              <dt>Fallback timezone</dt>
              <dd className="mono">{opts.fallbackTz.trim() || 'UTC'}</dd>
              <dt>Video compression</dt>
              <dd>{LEVEL_LABELS[opts.videoCompression]}</dd>
              <dt>Image compression</dt>
              <dd>{LEVEL_LABELS[opts.imageCompression]}</dd>
            </dl>
          </div>

          {planError ? <ErrorBanner>Could not create the job: {planError}</ErrorBanner> : null}
          {startError ? <ErrorBanner>Could not start the job: {startError}</ErrorBanner> : null}

          <div className="wizard-nav">
            <button className="btn btn-ghost" disabled={starting} onClick={() => setStep(2)}>
              ← Back
            </button>
            <button
              className="btn btn-primary btn-lg"
              disabled={starting || sources.length === 0}
              onClick={() => void handleStart()}
            >
              {starting ? <Spinner label={planning ? 'Re-planning with final options…' : 'Starting…'} /> : '▶ Start job'}
            </button>
          </div>
        </div>
      ) : null}
    </section>
  );
}
