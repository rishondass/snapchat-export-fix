import { useEffect, useRef } from 'react';
import { JobEvent, urls } from '../api';

/**
 * Subscribes to a job's SSE event stream (GET /api/jobs/{id}/events).
 *
 * - Pass null to disable the subscription.
 * - The handler is kept in a ref, so callers can pass an inline closure
 *   without tearing down and reopening the EventSource on every render.
 * - EventSource reconnects automatically on connection loss.
 */
export function useSSE(jobId: number | null, onEvent: (ev: JobEvent) => void): void {
  const handlerRef = useRef(onEvent);
  handlerRef.current = onEvent;

  useEffect(() => {
    if (jobId === null) return;
    const es = new EventSource(urls.jobEvents(jobId));
    es.onmessage = (e: MessageEvent<string>) => {
      let parsed: JobEvent;
      try {
        parsed = JSON.parse(e.data) as JobEvent;
      } catch {
        return; // ignore malformed frames
      }
      handlerRef.current(parsed);
    };
    return () => es.close();
  }, [jobId]);
}
