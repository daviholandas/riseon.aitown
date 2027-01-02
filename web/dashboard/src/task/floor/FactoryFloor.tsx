import { useCallback, useEffect } from 'react';
import { actions, state, syncLivePolling, traceKey, type TaskDetail } from '../../../js/app/shell.js';
import { t } from '../../i18n';
import { Icon } from '../../ui/Icon';
import { PartsList } from './PartsList';
import { Scene } from './Scene';
import { taskStations } from './stations';

export function FactoryFloor({ task }: { task: TaskDetail }) {
  const stations = taskStations(task);
  const currentId = state.detailUi.selectedPart;
  const selected =
    stations.find((s) => s.id === currentId) ||
    stations.find((s) => s.state === 'running') ||
    stations[0];

  const selectedRunId = selected?.runId || null;

  useEffect(() => {
    state.detailUi.selectedRun = selectedRunId;
    if (selectedRunId) {
      const key = traceKey(task.repo, task.number, selectedRunId);
      if (!state.runTraces[key]) {
        void actions.loadRunTrace(task.repo, task.number, selectedRunId, false);
      } else {
        syncLivePolling();
      }
    } else {
      syncLivePolling();
    }
    return () => {
      if (state.detailUi.selectedRun === selectedRunId) {
        state.detailUi.selectedRun = null;
        syncLivePolling();
      }
    };
  }, [task.repo, task.number, selectedRunId]);

  const onSelect = useCallback((id: string) => {
    actions.selectPart(id);
  }, []);

  return (
    <section className="iso-panel" aria-labelledby="floor-heading">
      <div className="af-row floor-head">
        <h2 id="floor-heading" className="floor-title af-mono">
          <Icon name="nav-factory" className="icon icon-xs" />
          <span>{t('floor.title')}</span>
        </h2>
      </div>
      <div className="iso-layout">
        <Scene stations={stations} selectedId={selected.id} onSelect={onSelect} />
        <PartsList task={task} stations={stations} selectedId={selected.id} onSelect={onSelect} />
      </div>
    </section>
  );
}
