import { useState } from "react";
import { sanitizeSingleLine } from "../../js/app/shell.js";
import { t } from "../i18n";

export function useAction() {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  async function run<T>(
    action: () => Promise<T>,
    onError?: (error: unknown) => void,
  ): Promise<T | undefined> {
    setBusy(true);
    setError(null);
    try {
      return await action();
    } catch (err) {
      onError?.(err);
      setError(
        err instanceof Error
          ? sanitizeSingleLine(err.message)
          : t("projects.error"),
      );
      return undefined;
    } finally {
      setBusy(false);
    }
  }
  return { busy, error, setError, run };
}
