import { useIsMutating } from "@tanstack/react-query";

/** The mutation key of reset and end session. */
export const SESSION_KEY = ["ops", "session"] as const;

/** True while this page waits for a reset or an end session. */
export function useSessionRunning(): boolean {
  return useIsMutating({ mutationKey: SESSION_KEY }) > 0;
}
