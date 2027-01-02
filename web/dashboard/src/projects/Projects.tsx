import { useState } from "react";
import {
  actions,
  sanitizeSingleLine,
  state,
  type Project,
} from "../../js/app/shell.js";
import { t } from "../i18n";
import { ProjectCard } from "./ProjectCard";
import { DisconnectDialog } from "./DisconnectDialog";
import { PauseDialog } from "./PauseDialog";
import { RepositoryPicker } from "./RepositoryPicker";

export function Projects() {
  const [picker, setPicker] = useState<string | null>(null);
  const [pausing, setPausing] = useState<Project | null>(null);
  const [disconnecting, setDisconnecting] = useState<Project | null>(null);
  const projects = state.projects.data?.projects ?? [];
  return (
    <main id="main-content" className="af-main" tabIndex={-1}>
      <div className="af-stack">
        <div className="af-row projects-head">
          <h1 id="connected-projects-heading" className="af-title">
            {t("projects.title")}
          </h1>
          <button
            type="button"
            className="af-btn af-btn-forge af-btn-xs"
            data-focus-key="projects-prepare"
            onClick={() => setPicker("")}
          >
            {t("projects.prepare")}
          </button>
        </div>
        {state.projects.loading && !state.projects.data ? (
          <p>{t("projects.loading")}</p>
        ) : state.projects.error && !state.projects.data ? (
          <div className="af-card af-rail-crit">
            <p role="alert">{sanitizeSingleLine(state.projects.error)}</p>
            <button
              type="button"
              className="af-btn"
              onClick={() => void actions.loadProjects(false)}
            >
              {t("projects.retry")}
            </button>
          </div>
        ) : projects.length === 0 ? (
          <div className="af-card">{t("projects.empty")}</div>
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
        {picker !== null && (
          <RepositoryPicker
            initialRepo={picker}
            onClose={() => setPicker(null)}
          />
        )}
        {pausing && (
          <PauseDialog project={pausing} onClose={() => setPausing(null)} />
        )}
        {disconnecting && (
          <DisconnectDialog
            project={disconnecting}
            onClose={() => setDisconnecting(null)}
          />
        )}
      </div>
    </main>
  );
}
