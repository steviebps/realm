import { Button, Drawer, DrawerHeader, DrawerItems, Spinner } from 'flowbite-react';
import { useQuery } from '@tanstack/react-query';
import { getHistory } from '../api';

type Props = {
  path: string;
  open: boolean;
  onClose: () => void;
  /** Offers to restore earlier revisions; omitted for users who cannot edit. */
  onRestore?: (revision: number) => void;
  /** Why the latest restore failed, if it did. */
  error?: string;
};

const operationLabel = { put: 'saved', patch: 'patched', delete: 'deleted' } as const;

/**
 * Marks the user a change names (`onBehalfOf`) as the claim of the delegate key that made it: realm authenticated
 * only the key.
 */
const unverifiedNote = 'named by the key, not verified by realm';

export const HistoryDrawer = ({ path, open, onClose, onRestore, error: restoreError }: Props) => {
  const { data, isLoading, error } = useQuery({
    queryKey: ['history', path],
    queryFn: () => getHistory(path),
    enabled: open,
  });

  return (
    // Closed, Flowbite's drawer is only moved off-screen: inert keeps the keyboard and screen readers out of it.
    <Drawer
      open={open}
      onClose={onClose}
      position="right"
      className="w-full max-w-md"
      aria-label="Change history"
      inert={!open}
    >
      <DrawerHeader title="Change history" />
      <DrawerItems>
        {isLoading && <Spinner />}
        {error instanceof Error && <p className="text-red">{error.message}</p>}
        {restoreError && (
          <p role="alert" className="mb-2 text-sm text-red">
            {restoreError}
          </p>
        )}
        {data?.length === 0 && <p className="text-slate">No changes recorded yet.</p>}
        <ol className="flex flex-col gap-2">
          {data?.map((rev, i) => (
            <li key={rev.revision} className="flex items-center justify-between gap-2 rounded border border-line p-2">
              <div className="text-sm">
                <div className="font-medium break-words">
                  #{rev.revision} {operationLabel[rev.operation] ?? rev.operation} by {rev.actor}
                  {rev.onBehalfOf && ` for ${rev.onBehalfOf}`}
                  {i === 0 && <span className="ml-1 text-slate">(current)</span>}
                </div>
                {rev.onBehalfOf && <div className="text-sm text-slate italic">{unverifiedNote}</div>}
                <time className="text-slate" dateTime={rev.time}>
                  {new Date(rev.time).toLocaleString()}
                </time>
              </div>
              {onRestore && i > 0 && rev.operation !== 'delete' && (
                <Button size="xs" color="light" onClick={() => onRestore(rev.revision)}>
                  Restore…
                </Button>
              )}
            </li>
          ))}
        </ol>
      </DrawerItems>
    </Drawer>
  );
};
