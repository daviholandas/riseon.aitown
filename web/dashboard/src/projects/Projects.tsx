import { useState } from 'react';
import { actions, sanitizeSingleLine, state, type Project } from '../../js/app/shell.js';
import { t } from '../i18n';
import { ProjectCard } from './ProjectCard';
import { DisconnectDialog } from './DisconnectDialog';
import { PauseDialog } from './PauseDialog';
import { RepositoryPicker } from './RepositoryPicker';
import { Preparation } from './Preparation';

const dismissedPreparations = new Set<string>();
const connectedInSession = new Set<string>();

export function Projects() {
  const [, redrawPreparations] = useState(0);
  const [focusPrep, setFocusPrep] = useState<string | null>(null);
  const [picker, setPicker] = useState<string | null>(null);
  const [pausing, setPausing] = useState<Project | null>(null);
  const [disconnecting, setDisconnecting] = useState<Project | null>(null);
  const projects = state.projects.data?.projects ?? [];
  return (
    <main id="main-content" className="af-main" tabIndex={-1}>
      <div className="af-stack">
        <div className="af-row projects-head">
          <h1 id="connected-projects-heading" className="af-title">
            {t('projects.title')}
          </h1>
          <button
            type="button"
            className="af-btn af-btn-forge af-btn-xs"
            data-focus-key="projects-prepare"
            onClick={() => setPicker('')}
          >
            {t('projects.prepare')}
          </button>
        </div>
        {state.projects.loading && !state.projects.data ? (
          <p>{t('projects.loading')}</p>
        ) : state.projects.error && !state.projects.data ? (
          <div className="af-card af-rail-crit">
            <p role="alert">{sanitizeSingleLine(state.projects.error)}</p>
            <button type="button" className="af-btn" onClick={() => void actions.loadProjects(false)}>
              {t('projects.retry')}
            </button>
          </div>
        ) : projects.length === 0 ? (
          <div className="af-card">{t('projects.empty')}</div>
        ) : (
          <div className="af-grid-2 projects-grid">
            {projects.map((project) => (
              <ProjectCard
                key={project.repo}
                project={project}
                onPause={setPausing}
                onCheck={setPicker}
                onDisconnect={setDisconnecting}
              />
            ))}
          </div>
        )}
        {(state.preparations.data?.preparations ?? [])
          .filter(
            (prep) =>
              !dismissedPreparations.has(prep.id) &&
              (['diagnosing', 'choices', 'pr_open', 'merged', 'failed'].includes(prep.state) ||
                (prep.state === 'connected' && connectedInSession.has(prep.id))),
          )
          .map((prep) => (
            <Preparation
              key={prep.id}
              prep={prep}
              focus={focusPrep === prep.repo}
              onFocused={() => setFocusPrep(null)}
              onConnected={() => {
                connectedInSession.add(prep.id);
                redrawPreparations((n) => n + 1);
              }}
              onDismiss={() => {
                dismissedPreparations.add(prep.id);
                redrawPreparations((n) => n + 1);
              }}
            />
          ))}
        {picker !== null && (
          <RepositoryPicker
            initialRepo={picker}
            onClose={() => setPicker(null)}
            onPrepared={(repo) => {
              setPicker(null);
              const prep = state.preparations.data?.preparations.find((item) => item.repo === repo);
              if (prep) dismissedPreparations.delete(prep.id);
              setFocusPrep(repo);
            }}
          />
        )}
        {pausing && <PauseDialog project={pausing} onClose={() => setPausing(null)} />}
        {disconnecting && <DisconnectDialog project={disconnecting} onClose={() => setDisconnecting(null)} />}
      </div>
    </main>
  );
}
