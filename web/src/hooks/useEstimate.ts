import { useEffect, useState } from 'react';
import { api, CompressionLevel, Estimate, errorMessage } from '../api';

// Estimates really encode media samples server-side and take several seconds,
// so results are cached per (jobId, videoLevel, imageLevel) for the whole
// session, and concurrent requests for the same key are deduplicated.
const cache = new Map<string, Estimate>();
const inflight = new Map<string, Promise<Estimate>>();

export interface EstimateState {
  estimate: Estimate | null;
  loading: boolean;
  error: string | null;
  /** True when both levels are lossless: no re-encoding happens at all. */
  lossless: boolean;
}

export function useEstimate(
  jobId: number | null,
  video: CompressionLevel,
  image: CompressionLevel,
): EstimateState {
  const [state, setState] = useState<EstimateState>({
    estimate: null,
    loading: false,
    error: null,
    lossless: true,
  });

  useEffect(() => {
    if (jobId === null) {
      setState({ estimate: null, loading: false, error: null, lossless: true });
      return;
    }
    if (video === 'lossless' && image === 'lossless') {
      // Nothing is re-encoded; output size ≈ input size and processing is
      // limited to remuxing/metadata, so there is nothing to measure.
      setState({ estimate: null, loading: false, error: null, lossless: true });
      return;
    }

    const key = `${jobId}:${video}:${image}`;
    const cached = cache.get(key);
    if (cached) {
      setState({ estimate: cached, loading: false, error: null, lossless: false });
      return;
    }

    let alive = true;
    setState({ estimate: null, loading: true, error: null, lossless: false });

    // Small debounce so dragging a slider across positions doesn't fire a
    // sampling encode for every intermediate stop.
    const timer = setTimeout(() => {
      let p = inflight.get(key);
      if (!p) {
        p = api.estimateJob(jobId, video, image);
        inflight.set(key, p);
        p.then(
          (est) => {
            cache.set(key, est);
            inflight.delete(key);
          },
          () => {
            inflight.delete(key);
          },
        );
      }
      p.then(
        (est) => {
          if (alive) setState({ estimate: est, loading: false, error: null, lossless: false });
        },
        (e: unknown) => {
          if (alive) {
            setState({ estimate: null, loading: false, error: errorMessage(e), lossless: false });
          }
        },
      );
    }, 350);

    return () => {
      alive = false;
      clearTimeout(timer);
    };
  }, [jobId, video, image]);

  return state;
}
