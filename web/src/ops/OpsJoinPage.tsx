import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { useApi } from "../api/ApiScope";
import { fetchJoinCode, rotateJoinCode } from "../api/join";
import { useAuth } from "../auth/AuthProvider";
import { JoinQrPanel } from "./JoinQrPanel";

const JOIN_CODE_KEY = ["join", "code"] as const;
/** Guest count refresh while the page is visible; TanStack pauses it in a hidden tab. */
const REFRESH_MS = 5_000;

/** The presenter page behind /ops/join: the audience join QR and code, for users with the ops role. */
export function OpsJoinPage() {
  const { user } = useAuth();
  return (
    <div className="ops">
      <div className="ops__inner">
        {user?.roles.includes("ops") ? <JoinCodeSection /> : <PresenterOnly />}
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
        <div className="ops__state" role="alert">
          <h2 className="ops__state-title">We couldn't load the join code</h2>
          <p className="subtle">Check that the join service is running, then try again.</p>
          <div className="actions">
            <button className="btn btn--primary" onClick={() => void query.refetch()} disabled={query.isFetching}>
              Try again
            </button>
          </div>
        </div>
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

function PresenterOnly() {
  return (
    <div className="ops__state">
      <h1 className="ops__state-title">Presenter access only</h1>
      <p className="subtle">Sign in with a presenter account to show the audience join code.</p>
      <div className="actions">
        <Link className="btn btn--primary" to="/ride">
          Go to Ride
        </Link>
      </div>
    </div>
  );
}
