/** Heads a section; a group of flags says how many it has, and how many of them are shown when that is fewer. */
export const GroupHeading = ({
  id,
  shown,
  total,
  children,
}: {
  id?: string;
  shown?: number;
  total?: number;
  children: React.ReactNode;
}) => (
  <h2 id={id} className="flex items-baseline gap-2 border-b-2 border-ink pb-2 font-semibold">
    <span>{children}</span>{' '}
    {total !== undefined && (
      <span className="text-sm font-normal text-slate">{shown === total ? total : `${shown} of ${total}`}</span>
    )}
  </h2>
);
