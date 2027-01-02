import {
  actions,
  sanitizeSingleLine,
  type Project,
} from "../../js/app/shell.js";
import { t } from "../i18n";
import { Dialog } from "../ui/Dialog";
import { useAction } from "./useAction";

export function DisconnectDialog({
  project,
  onClose,
}: {
  project: Project;
  onClose: () => void;
}) {
  const { busy, error, run } = useAction();
  const disconnect = () =>
    run(async () => {
      await actions.disconnectProject(project.repo);
      onClose();
    });
  return (
    <Dialog
      title={t("projects.disconnectTitle", {
        repo: sanitizeSingleLine(project.repo),
      })}
      onClose={onClose}
      busy={busy}
      error={error}
      footer={
        <>
          <button
            type="button"
            className="af-btn"
            disabled={busy}
            onClick={onClose}
          >
            {t("projects.cancel")}
          </button>
          <button
            type="button"
            className="af-btn af-btn-crit"
            data-focus-key="project-disconnect-confirm"
            disabled={busy}
            onClick={() => void disconnect()}
          >
            {t("projects.disconnect")}
          </button>
        </>
      }
    >
      <p>{t("projects.disconnectBody")}</p>
    </Dialog>
  );
}
