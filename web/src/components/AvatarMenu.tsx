import { Link } from "@tanstack/react-router";
import { useEffect, useRef, useState } from "react";
import { useAuth } from "../auth/AuthProvider";

function initials(name: string): string {
  const parts = name.split(/[^a-z0-9]+/i).filter(Boolean);
  const letters = parts.length > 1 ? parts[0]!.charAt(0) + parts[1]!.charAt(0) : name.slice(0, 2);
  return letters.toUpperCase();
}

interface AvatarMenuProps {
  /** Pages listed above the sign-out item, for a header without links of its own. */
  links?: readonly { to: "/ride" | "/trips"; label: string }[];
}

/** The signed-in user's avatar button and its menu: who they are, any links, and Log out (Leave for a guest). */
export function AvatarMenu({ links = [] }: AvatarMenuProps) {
  const { user, mode, logout } = useAuth();
  const guest = mode === "guest";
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
        {guest ? "G" : initials(user.name)}
      </button>
      {open && (
        <div className="menu" role="menu">
          <div className="menu__who">
            <span className="menu__name">{user.name}</span>
            <span className="tier">{user.tier}</span>
          </div>
          {links.map(({ to, label }) => (
            <Link key={to} to={to} className="menu__item" role="menuitem">
              {label}
            </Link>
          ))}
          <button className="menu__item" role="menuitem" onClick={() => void logout()}>
            {guest ? "Leave" : "Log out"}
          </button>
        </div>
      )}
    </div>
  );
}
