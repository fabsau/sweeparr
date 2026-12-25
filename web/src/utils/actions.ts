import type { ToastTone } from "../components/Toast";

// Event handlers cannot return rejected promises to React. Keep failures visible
// through the same toast flow used by successful table and engine actions.
export function withFeedback<Args extends unknown[]>(
  action: (...args: Args) => Promise<unknown>,
  notify: (message: string, tone?: ToastTone) => void,
): (...args: Args) => Promise<void> {
  return async (...args) => {
    try {
      await action(...args);
    } catch (reason) {
      notify(reason instanceof Error ? reason.message : String(reason), "error");
    }
  };
}
