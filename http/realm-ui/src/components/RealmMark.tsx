/** Realm's mark: a flag of two stripes, drawn as the flags in its lists are. */
export const RealmMark = ({ className }: { className?: string }) => (
  <svg viewBox="0 0 24 24" aria-hidden="true" className={className}>
    <path d="M3 1h3v22H3z" className="fill-ink" />
    <path d="M6 2h16v7H6z" className="fill-blue" />
    <path d="M6 9h10v7H6z" className="fill-yellow" />
  </svg>
);
