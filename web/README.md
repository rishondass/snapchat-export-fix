# snapfix web frontend

Single-page React app for snapfix, the self-hosted tool that repairs Snapchat
Memories exports. Served in production by the Go binary, which embeds `web/dist`
and serves it at `/`.

## Stack

- Vite + React 18 + TypeScript (strict), plain CSS (`src/styles.css`, CSS
  variables, light/dark via `prefers-color-scheme`).
- Runtime dependencies are just `react` and `react-dom`; no router, no UI kit.
  View switching is plain component state in `src/App.tsx`.

## Development

Start the Go server on `:8080`, then:

```sh
npm install
npm run dev
```

Vite serves the app on its own port and proxies `/api/*` to
`http://localhost:8080` (see `vite.config.ts`; SSE passes through the proxy).

## Build

```sh
npm run build
```

Runs `tsc --noEmit` and then produces `web/dist/`, which the Go binary embeds.
`npm run preview` serves the production build locally.

## Layout

- `src/api.ts` — typed API client (all endpoints + shared types + URL builders).
- `src/hooks/useSSE.ts` — EventSource lifecycle for `/api/jobs/{id}/events`.
- `src/hooks/useDraftJob.ts` — wizard draft-job logic (options are fixed at job
  creation, so plan-affecting changes re-create the job; superseded drafts are
  abandoned in state `ready`).
- `src/hooks/useEstimate.ts` — size estimates, cached per
  `(jobId, videoLevel, imageLevel)`.
- `src/views/` — Jobs list, New Job wizard, job dashboard, warnings review,
  output browser.
- `src/components/ui.tsx` — badges, progress bars, spinner, banners.
