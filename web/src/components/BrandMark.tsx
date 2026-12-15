/** The Hail "H" mark, in the current brand colour. */
export function BrandMark({ size = 26, className }: { size?: number; className?: string }) {
  return (
    <svg className={className} width={size} height={size} viewBox="0 0 32 32" aria-hidden="true">
      <rect width="32" height="32" rx="9" fill="currentColor" />
      <path d="M10 8v16M22 8v16M10 16h12" stroke="var(--bg)" strokeWidth="3.4" strokeLinecap="round" />
    </svg>
  );
}
