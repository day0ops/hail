import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useApi } from "../api/ApiScope";
import { fetchJoinCode, rotateJoinCode } from "../api/join";
import { useAuth } from "../auth/AuthProvider";
import { JoinCodeError } from "./JoinCodeError";
import { JoinQrPanel } from "./JoinQrPanel";
import { PresenterOnly } from "./PresenterOnly";

const JOIN_CODE_KEY = ["join", "code"] as const;
/** Guest count refresh while the page is visible; TanStack pauses it in a hidden tab. */
const REFRESH_MS = 5_000;

/** The presenter page behind /ops/join: the audience join QR and code, for users with the ops role. */
export function OpsJoinPage() {
  const { user } = useAuth();
  if (!user?.roles.includes("ops")) return <PresenterOnly />;
  return (
    <div className="ops">
      <div className="ops__inner">
        <JoinCodeSection />
      </div>
    </div>
  );
}

function JoinCodeSection() {
  const api = useApi();
  const queryClient = useQueryClient();
  const query = useQuery({
    queryKey: JOIN_CODE_KEY,
    queryFn: ({ signal }) => fetchJoinCode(api, signal),
    refetchInterval: REFRESH_MS,
  });

  const rotate = async () => {
    const next = await rotateJoinCode(api);
    // A poll that read the old code before the rotate must not overwrite the new one.
    await queryClient.cancelQueries({ queryKey: JOIN_CODE_KEY });
    queryClient.setQueryData(JOIN_CODE_KEY, next);
  };

  return (
    <>
      <header className="ops__head">
        <p className="label">Presenter</p>
        <h1 className="headline">Audience join</h1>
        <p className="subtle">Put this on screen. Anyone who scans it rides as a guest, no account needed.</p>
      </header>
      {query.data ? (
        <JoinQrPanel {...query.data} onRotate={rotate} />
      ) : query.isError ? (
        <JoinCodeError onRetry={() => void query.refetch()} retrying={query.isFetching} />
      ) : (
        <div className="join-qr join-qr--skeleton" role="status" aria-label="Loading the join code">
          <div className="join-qr__code-box">
            <span className="skeleton__line join-qr__qr-skeleton" />
          </div>
          <div className="join-qr__info skeleton">
            <span className="skeleton__line skeleton__line--sm" />
            <span className="skeleton__line skeleton__line--lg" />
            <span className="skeleton__line" />
          </div>
        </div>
      )}
    </>
  );
}
