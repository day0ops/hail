import { Link } from "@tanstack/react-router";
import { useAuth } from "../auth/AuthProvider";
import { useTheme } from "../theme/ThemeProvider";
import { AvatarMenu } from "./AvatarMenu";
import { BrandMark } from "./BrandMark";

function ThemeIcon({ theme }: { theme: "night" | "soft" }) {
  return theme === "night" ? (
    <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <circle cx="12" cy="12" r="4" />
      <path d="M12 2v2M12 20v2M4.9 4.9l1.4 1.4M17.7 17.7l1.4 1.4M2 12h2M20 12h2M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4" />
    </svg>
  ) : (
    <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <path d="M21 12.8A9 9 0 1 1 11.2 3a7 7 0 0 0 9.8 9.8z" />
    </svg>
  );
}

/** App header: brand, primary links, the theme toggle and the account menu. */
export function TopNav() {
  const { user } = useAuth();
  const { theme, setTheme } = useTheme();
  const next = theme === "night" ? "soft" : "night";

  return (
    <header className="nav">
      <Link to="/ride" className="nav__brand" aria-label="Hail">
        <BrandMark className="nav__mark" />
        <span>Hail</span>
      </Link>
      <nav className="nav__links" aria-label="Primary">
        <Link to="/ride" className="nav__link" activeProps={{ "aria-current": "page" }}>
          Ride
        </Link>
        <Link to="/trips" className="nav__link" activeProps={{ "aria-current": "page" }}>
          Trips
        </Link>
        {user?.roles.includes("ops") && (
          <Link to="/ops" className="nav__link" activeProps={{ "aria-current": "page" }}>
            Console
          </Link>
        )}
      </nav>
      <div className="nav__spacer" />
      <button
        className="nav__icon-btn"
        aria-label={`Switch to ${next === "night" ? "Night" : "Soft"} theme`}
        onClick={() => setTheme(next)}
      >
        <ThemeIcon theme={theme} />
      </button>
      <AvatarMenu />
    </header>
  );
}
