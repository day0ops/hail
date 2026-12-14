import { Link } from "@tanstack/react-router";
import { useEffect, useRef, useState } from "react";
import { useAuth } from "../auth/AuthProvider";
import { useTheme } from "../theme/ThemeProvider";

function initials(name: string): string {
  const parts = name.split(/[^a-z0-9]+/i).filter(Boolean);
  const letters = parts.length > 1 ? parts[0]!.charAt(0) + parts[1]!.charAt(0) : name.slice(0, 2);
  return letters.toUpperCase();
}

function BrandMark() {
  return (
    <svg className="nav__mark" width="26" height="26" viewBox="0 0 32 32" aria-hidden="true">
      <rect width="32" height="32" rx="9" fill="currentColor" />
      <path d="M10 8v16M22 8v16M10 16h12" stroke="var(--bg)" strokeWidth="3.4" strokeLinecap="round" />
    </svg>
  );
}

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

function AvatarMenu() {
  const { user, logout } = useAuth();
  const [open, setOpen] = useState(false);
  const wrapRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!open) return;
    const onPointer = (e: PointerEvent) => {
      if (!wrapRef.current?.contains(e.target as Node)) setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOpen(false);
    };
    document.addEventListener("pointerdown", onPointer);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("pointerdown", onPointer);
      document.removeEventListener("keydown", onKey);
    };
  }, [open]);

  if (!user) return null;

  return (
    <div className="nav__menu-wrap" ref={wrapRef}>
      <button
        className="avatar-btn"
        aria-label="Account menu"
        aria-haspopup="menu"
        aria-expanded={open}
        onClick={() => setOpen((o) => !o)}
      >
        {initials(user.name)}
      </button>
      {open && (
        <div className="menu" role="menu">
          <div className="menu__who">
            <span className="menu__name">{user.name}</span>
            <span className="tier">{user.tier}</span>
          </div>
          <button className="menu__item" role="menuitem" onClick={() => void logout()}>
            Log out
          </button>
        </div>
      )}
    </div>
  );
}

/** App header: brand, primary links, the theme toggle and the account menu. */
export function TopNav() {
  const { theme, setTheme } = useTheme();
  const next = theme === "night" ? "soft" : "night";

  return (
    <header className="nav">
      <Link to="/ride" className="nav__brand" aria-label="Hail">
        <BrandMark />
        <span>Hail</span>
      </Link>
      <nav className="nav__links" aria-label="Primary">
        <Link to="/ride" className="nav__link" activeProps={{ "aria-current": "page" }}>
          Ride
        </Link>
        <span className="nav__link" role="link" aria-disabled="true">
          Trips <span className="nav__soon">Soon</span>
        </span>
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
