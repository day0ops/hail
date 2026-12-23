interface JoinCodeErrorProps {
  onRetry: () => void;
  /** True while a retry is running. */
  retrying: boolean;
}

/** Shown in place of the join panel when the join code cannot load. */
export function JoinCodeError({ onRetry, retrying }: JoinCodeErrorProps) {
  return (
    <div className="ops__state" role="alert">
      <h2 className="ops__state-title">We couldn't load the join code</h2>
      <p className="subtle">Check that the join service is running, then try again.</p>
      <div className="actions">
        <button type="button" className="btn btn--primary" onClick={onRetry} disabled={retrying}>
          Try again
        </button>
      </div>
    </div>
  );
}
