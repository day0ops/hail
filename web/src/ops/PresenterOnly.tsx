import { Link } from "@tanstack/react-router";

/** Shown in place of a presenter page, for a signed-in user without the ops role. */
export function PresenterOnly() {
  return (
    <div className="ops">
      <div className="ops__inner">
        <div className="ops__state">
          <h1 className="ops__state-title">Presenter access only</h1>
          <p className="subtle">Sign in with a presenter account to open this page.</p>
          <div className="actions">
            <Link className="btn btn--primary" to="/ride">
              Go to Ride
            </Link>
          </div>
        </div>
      </div>
    </div>
  );
}
