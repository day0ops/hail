import QRCode from "qrcode";
import { useMemo, useState } from "react";

/** Blank modules around the code, the minimum scanners expect. */
const QUIET_ZONE = 4;

/** One SVG path for the dark modules, merging horizontal runs to keep it small. */
function qrPath(value: string): { size: number; d: string } {
  const { modules } = QRCode.create(value, { errorCorrectionLevel: "M" });
  const n = modules.size;
  let d = "";
  for (let y = 0; y < n; y++) {
    for (let x = 0; x < n; ) {
      if (!modules.get(y, x)) {
        x++;
        continue;
      }
      let run = 1;
      while (x + run < n && modules.get(y, x + run)) run++;
      d += `M${x + QUIET_ZONE} ${y + QUIET_ZONE}h${run}v1h-${run}z`;
      x += run;
    }
  }
  return { size: n + QUIET_ZONE * 2, d };
}

/** Target rendered width of the QR in CSS px; .join-qr__code-box reserves this size. */
const QR_TARGET_PX = 360;

/**
 * Renders value as a QR code, drawn in the browser as dark on light whatever
 * the theme. Each module gets a whole number of pixels, since fractional
 * modules render at uneven widths.
 */
function QrCode({ value }: { value: string }) {
  const { size, d } = useMemo(() => qrPath(value), [value]);
  const px = Math.max(1, Math.floor(QR_TARGET_PX / size)) * size;
  return (
    <svg
      className="qr"
      width={px}
      height={px}
      viewBox={`0 0 ${size} ${size}`}
      role="img"
      aria-label={`QR code for ${value}`}
      shapeRendering="crispEdges"
    >
      <rect width={size} height={size} fill="#ffffff" />
      <path d={d} fill="#0b0f14" />
    </svg>
  );
}

function isLocalhost(url: string): boolean {
  try {
    const host = new URL(url).hostname;
    return host === "localhost" || host.endsWith(".localhost") || host === "127.0.0.1" || host === "[::1]";
  } catch {
    return false;
  }
}

/** Props for JoinQrPanel: the join code state from GET /api/join/code, and how to rotate it. */
export interface JoinQrPanelProps {
  code: string;
  joinUrl: string;
  guests: number;
  cap: number;
  /** Rotates the join code; the panel shows it busy until this settles. */
  onRotate: () => Promise<void>;
}

/**
 * The presenter's audience join panel: a QR code for joinUrl, the code
 * itself, the live guest count against the cap and a rotate button. Warns
 * when joinUrl points at localhost, which audience phones cannot reach.
 */
export function JoinQrPanel({ code, joinUrl, guests, cap, onRotate }: JoinQrPanelProps) {
  const [rotating, setRotating] = useState(false);
  const [failed, setFailed] = useState(false);

  const rotate = async () => {
    setRotating(true);
    setFailed(false);
    try {
      await onRotate();
    } catch (err) {
      console.warn("rotate join code:", err);
      setFailed(true);
    } finally {
      setRotating(false);
    }
  };

  const fill = cap > 0 ? Math.min(guests / cap, 1) : 0;

  return (
    <section className="join-qr" aria-label="Audience join">
      <div className="join-qr__code-box">
        <QrCode value={joinUrl} />
      </div>
      <div className="join-qr__info">
        <p className="label">Join code</p>
        <p className="join-qr__code">{code}</p>
        <p className="join-qr__url">{joinUrl}</p>
        {isLocalhost(joinUrl) && (
          <p className="join-qr__warn" role="note">
            Phones can't reach localhost. Use an HTTPS hostname for audience join.
          </p>
        )}
        <div className="join-qr__count">
          <p className="join-qr__guests">
            {guests} of {cap} joined
          </p>
          <div className="progress join-qr__bar" aria-hidden="true">
            <div className="progress__fill" style={{ transform: `scaleX(${fill})` }} />
          </div>
        </div>
        <div className="actions join-qr__actions">
          <button className="btn btn--ghost" onClick={() => void rotate()} disabled={rotating} aria-busy={rotating}>
            {rotating ? "Rotating" : "Rotate code"}
          </button>
        </div>
        {failed && (
          <p className="alert" role="alert">
            We couldn't rotate the code. Try again.
          </p>
        )}
      </div>
    </section>
  );
}
