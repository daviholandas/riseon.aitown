import type { Preparation } from '../../../js/app/shell.js';

export interface StepProps {
  prep: Preparation;
  busy: boolean;
  error: string | null;
  readOnly: boolean;
  run: <T>(action: () => Promise<T>) => Promise<T | undefined>;
  onCancel: () => void;
  onDismiss: () => void;
  onConnected: () => void;
}
