import { useEffect, useState } from 'react';
import { api, SystemInfo } from './api';
import { JobsList } from './views/JobsList';
import { NewJobWizard } from './views/NewJobWizard';
import { JobDetail } from './views/JobDetail';
import { WarningsView } from './views/WarningsView';
import { OutputView } from './views/OutputView';

type View =
  | { name: 'jobs' }
  | { name: 'new' }
  | { name: 'job'; id: number }
  | { name: 'warnings'; id: number }
  | { name: 'output'; id: number };

function Logo() {
  return (
    <svg viewBox="0 0 32 32" width="26" height="26" aria-hidden="true">
      <rect width="32" height="32" rx="7" fill="var(--accent)" />
      <path d="M18.5 5 9 18h5.5L13 27l9.5-13H17z" fill="var(--accent-contrast)" />
    </svg>
  );
}

export default function App() {
  const [view, setView] = useState<View>({ name: 'jobs' });
  const [system, setSystem] = useState<SystemInfo | null>(null);

  useEffect(() => {
    api
      .getSystem()
      .then(setSystem)
      .catch(() => setSystem(null));
  }, []);

  const openJob = (id: number) => setView({ name: 'job', id });

  return (
    <div className="app">
      <header className="topbar">
        <button className="brand" onClick={() => setView({ name: 'jobs' })}>
          <Logo />
          <span className="brand-name">snapfix</span>
          <span className="brand-tag">Snapchat Memories repair</span>
        </button>
        <div className="topbar-right">
          {system ? (
            <>
              {system.gpu ? (
                <span className="chip chip-gpu" title={`encoder: ${system.gpu.encoder}, sessions: ${system.gpu.sessions}`}>
                  GPU {system.gpu.vendor}
                </span>
              ) : null}
              <span className="chip" title={`${system.os} · ${system.cores} cores`}>
                {system.os} · {system.cores}c
              </span>
              <span className="chip chip-version">{system.version}</span>
            </>
          ) : null}
        </div>
      </header>

      {system && system.missingTools.length > 0 ? (
        <div className="banner banner-error tool-banner">
          <strong>Missing tools: {system.missingTools.join(', ')}.</strong> snapfix needs them on
          the server’s PATH to process media — jobs may fail or skip files until they are
          installed.
          <span className="dim">
            {' '}
            Found:{' '}
            {Object.entries(system.tools)
              .map(([name, ver]) => `${name} ${ver}`)
              .join(', ') || 'none'}
          </span>
        </div>
      ) : null}

      <main className="content">
        {view.name === 'jobs' ? (
          <JobsList onOpenJob={openJob} onNewJob={() => setView({ name: 'new' })} />
        ) : view.name === 'new' ? (
          <NewJobWizard
            system={system}
            onCancel={() => setView({ name: 'jobs' })}
            onOpenJob={openJob}
          />
        ) : view.name === 'job' ? (
          <JobDetail
            id={view.id}
            onBack={() => setView({ name: 'jobs' })}
            onWarnings={() => setView({ name: 'warnings', id: view.id })}
            onOutput={() => setView({ name: 'output', id: view.id })}
          />
        ) : view.name === 'warnings' ? (
          <WarningsView jobId={view.id} onBack={() => openJob(view.id)} />
        ) : (
          <OutputView jobId={view.id} onBack={() => openJob(view.id)} />
        )}
      </main>

      <footer className="footer dim small">
        snapfix · fixes EXIF/GPS metadata, merges split recordings, restores captions
        {system ? ` · output: ${system.outputDir}` : ''}
      </footer>
    </div>
  );
}
