import { useQueryClient } from "@tanstack/react-query";
import { useApi } from "../api/ApiScope";
import { rotateJoinCode } from "../api/join";
import { Dialog } from "../components/Dialog";
import { JoinCodeError } from "../ops/JoinCodeError";
import { JoinQrPanel } from "../ops/JoinQrPanel";
import { useConsoleQueries } from "./useConsoleQueries";

const JOIN_CODE_KEY = ["join", "code"] as const;

/** Modal over the audience join QR, opened from the top bar's "Join the ride" button. */
export function JoinOverlay({ onClose }: { onClose: () => void }) {
  const api = useApi();
  const queryClient = useQueryClient();
  const { joinCode } = useConsoleQueries();

  const rotate = async () => {
    const next = await rotateJoinCode(api);
    // A poll that read the old code before the rotate must not overwrite the new one.
    await queryClient.cancelQueries({ queryKey: JOIN_CODE_KEY });
    queryClient.setQueryData(JOIN_CODE_KEY, next);
  };

  return (
    <Dialog label="Join the ride" onClose={onClose}>
      <div className="console__join">
        <button type="button" className="console__join-close" aria-label="Close" onClick={onClose}>
          &times;
        </button>
        {joinCode.data ? (
          <JoinQrPanel {...joinCode.data} onRotate={rotate} />
        ) : joinCode.isError ? (
          <JoinCodeError onRetry={() => void joinCode.refetch()} retrying={joinCode.isFetching} />
        ) : (
          <p className="subtle">Loading the join code…</p>
        )}
      </div>
    </Dialog>
  );
}
