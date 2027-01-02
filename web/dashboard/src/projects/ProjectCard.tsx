import { useState } from "react";
import {
  actions,
  formatDateTime,
  NO_DATA,
  safeHttpsUrl,
  sanitizeSingleLine,
  type Project,
} from "../../js/app/shell.js";
import { t } from "../i18n";
import { Chip } from "../ui/parts";
import { useAction } from "./useAction";

export function ProjectCard({
  project: p,
  onPause,
  onCheck,
  onDisconnect,
}: {
  project: Project;
  onPause: (project: Project) => void;
  onCheck: (repo: string) => void;
  onDisconnect: (project: Project) => void;
}) {
  const [expanded, setExpanded] = useState(false);
  const { busy, error, run } = useAction();
  const url = safeHttpsUrl(`https://github.com/${p.repo}`);
  const github = url && new URL(url).hostname === "github.com" ? url : null;
  const metadata =
    p.deploy_configured == null
      ? NO_DATA
      : t(
          p.deploy_configured
            ? "projects.deployReady"
            : "projects.deployMissing",
        );
  const details = [
    typeof p.open === "number"
      ? t("projects.openCount", { count: String(p.open) })
      : NO_DATA,
    typeof p.in_progress === "number"
      ? t("projects.progressCount", { count: String(p.in_progress) })
      : NO_DATA,
    typeof p.active_runs === "number"
      ? t("projects.runCount", { count: String(p.active_runs) })
      : NO_DATA,
    p.default_branch &&
      t("projects.branch", { branch: sanitizeSingleLine(p.default_branch) }),
    p.source === "yaml"
      ? t("projects.sourceYaml")
      : p.source === "dashboard"
        ? t("projects.sourceDashboard")
        : null,
    p.paused_at && formatDateTime(p.paused_at),
  ]
    .filter(Boolean)
    .join(" · ");
  return (
    <article
      className={
        p.paused == null
          ? "af-card project-card"
          : p.paused
            ? "af-card af-rail-warn project-card"
            : "af-card af-rail-acid project-card"
      }
    >
      <div className="af-row">
        <strong className="af-mono projects-name">
          {sanitizeSingleLine(p.repo)}
        </strong>
        <Chip tone={p.paused == null ? undefined : p.paused ? "warn" : "acid"}>
          {p.paused == null
            ? NO_DATA
            : t(p.paused ? "projects.paused" : "projects.active")}
        </Chip>
      </div>
      <p className="af-mono projects-meta">{metadata}</p>
      {error && <p role="alert">{error}</p>}
      <div className="projects-card-actions">
        <button
          type="button"
          className="af-btn af-btn-xs projects-primary"
          data-focus-key={`project-${p.paused ? "resume" : "pause"}-${p.repo}`}
          disabled={busy || p.paused == null}
          onClick={() =>
            p.paused
              ? void run(() => actions.resumeProject(p.repo))
              : onPause(p)
          }
        >
          {p.paused ? "▶ " : "⏸ "}
          {t(p.paused ? "projects.resume" : "projects.pause")}
        </button>
        <div className="projects-more">
          <button
            type="button"
            className="af-btn af-btn-xs"
            aria-expanded={expanded}
            data-focus-key={`project-more-${p.repo}`}
            aria-label={`${t("projects.more")}: ${sanitizeSingleLine(p.repo)}`}
            onClick={() => setExpanded(!expanded)}
          >
            ⋯
          </button>
          {expanded && (
            <div className="projects-more-actions">
              <p className="af-mono projects-meta">{details}</p>
              {github && (
                <a
                  className="af-btn"
                  href={github}
                  target="_blank"
                  rel="noopener noreferrer"
                >
                  {t("projects.github")}
                </a>
              )}
              <button
                type="button"
                className="af-btn"
                data-focus-key={`project-check-${p.repo}`}
                onClick={() => onCheck(p.repo)}
              >
                {t("projects.check")}
              </button>
              <button
                type="button"
                className="af-btn af-btn-crit"
                title={
                  p.active_runs && p.active_runs > 0
                    ? t("projects.disconnectBusy")
                    : undefined
                }
                data-focus-key={`project-disconnect-${p.repo}`}
                disabled={busy || p.active_runs == null || p.active_runs > 0}
                onClick={() => {
                  onDisconnect(p);
                }}
              >
                {t("projects.disconnect")}
              </button>
            </div>
          )}
        </div>
      </div>
    </article>
  );
}
