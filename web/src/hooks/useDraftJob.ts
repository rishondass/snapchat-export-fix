import { useCallback, useRef, useState } from 'react';
import { api, CreateJobResult, errorMessage, JobOptions, Plan } from '../api';

export interface DraftJob {
  id: number;
  plan: Plan;
  /** The exact options the job was created with (options are fixed at creation). */
  options: JobOptions;
  /** JSON key of the sources the job was created with. */
  sourcesKey: string;
}

export function sourcesKeyOf(sources: string[]): string {
  return JSON.stringify(sources);
}

/**
 * Manages the wizard's draft job.
 *
 * Backend constraint: job options are fixed at creation time, but the
 * estimate endpoint needs an existing job. Strategy:
 *  - entering the Options step creates a job with the current options
 *    (planning runs synchronously server-side, a few seconds);
 *  - changing anything that affects the plan (sources, mergeSegments,
 *    gapSeconds) creates a fresh job and abandons the old one — superseded
 *    jobs stay in state "ready" and are harmless;
 *  - Start ensures the latest created job matches the final chosen options,
 *    creating one last job if any option drifted, then starts it.
 */
export function useDraftJob() {
  const [draft, setDraft] = useState<DraftJob | null>(null);
  const [planning, setPlanning] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const seq = useRef(0);

  const createDraft = useCallback(
    async (sources: string[], options: JobOptions): Promise<CreateJobResult | null> => {
      const my = ++seq.current;
      setPlanning(true);
      setError(null);
      try {
        const res = await api.createJob(sources, options);
        if (seq.current === my) {
          setDraft({ id: res.id, plan: res.plan, options, sourcesKey: sourcesKeyOf(sources) });
        }
        return res;
      } catch (e) {
        if (seq.current === my) setError(errorMessage(e));
        return null;
      } finally {
        if (seq.current === my) setPlanning(false);
      }
    },
    [],
  );

  /**
   * Returns the id of a job created with exactly `options`, creating a fresh
   * job if the current draft was created with different options or sources.
   * Returns null on failure (error state is set).
   */
  const ensureFinalJob = useCallback(
    async (sources: string[], options: JobOptions): Promise<number | null> => {
      const key = sourcesKeyOf(sources);
      if (
        draft &&
        draft.sourcesKey === key &&
        JSON.stringify(draft.options) === JSON.stringify(options)
      ) {
        return draft.id;
      }
      const res = await createDraft(sources, options);
      return res ? res.id : null;
    },
    [draft, createDraft],
  );

  const reset = useCallback(() => {
    seq.current++;
    setDraft(null);
    setPlanning(false);
    setError(null);
  }, []);

  return { draft, planning, error, createDraft, ensureFinalJob, reset };
}
