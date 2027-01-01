import { useState } from 'react';
import { Alert, Button } from 'flowbite-react';
import { Catalog, Flag } from '../models/response';
import { isKnownType } from '../utils/flags';
import { Provenance, Served, StackEntry } from '../utils/provenance';
import { plural } from '../utils/strings';
import { ChamberRef, Name, PathLink } from './ChamberName';
import { FlagRow, FlagTable } from './FlagTable';
import { GroupHeading } from './GroupHeading';

type LayerEntry = Extract<StackEntry, { kind: 'layer' }>;

type Props = {
  /** The path of the chamber being viewed. */
  here: string;
  /** Null when the lineage could not be loaded. */
  prov: Provenance | null;
  /** Why the lineage could not be loaded. */
  loadError: Error | null;
  onRetry: () => Promise<unknown>;
  catalog: Catalog;
  /**
   * Which inherited flags to show, while the user is looking for some: the notes on what parents don't serve are then
   * left out. Omitted to show everything.
   */
  matches?: (name: string, served: Served) => boolean;
  /** Starts overriding an inherited flag in this chamber; omitted for users who cannot edit. */
  onOverride?: (name: string, flag: Flag) => void;
};

/** A parent chamber gets a group when it serves flags here (never when the view is broken: then nothing is served). */
const isGroup = (entry: StackEntry): entry is LayerEntry => entry.kind === 'layer' && entry.served.length > 0;

const OverriddenList = ({ items, here }: { items: { name: string; by: string }[]; here: string }) => (
  <>
    {items.map(({ name, by }, i) => (
      <span key={name}>
        {i > 0 && ', '}
        <Name>{name}</Name> (by <ChamberRef path={by} here={here} />)
      </span>
    ))}
  </>
);

/** Flag keys, separated by commas, each with the chamber that seals it. */
const SealedList = ({ items }: { items: { name: string; by: string }[] }) => (
  <>
    {items.map(({ name, by }, i) => (
      <span key={name}>
        {i > 0 && ', '}
        <Name>{name}</Name> (sealed by <Name>{by}</Name>)
      </span>
    ))}
  </>
);

/** Why a parent chamber serves no flags here. */
const reasonFor = (entry: StackEntry, here: string, broken: boolean): React.ReactNode => {
  if (entry.kind === 'notInherited') return 'This server doesn’t apply its flags here.';
  if (entry.status === 'missing') return 'No chamber at this path.';
  if (entry.status === 'invalid') {
    return <span className="text-red">Can&rsquo;t be read: {entry.error ?? 'unknown error'}</span>;
  }
  if (entry.defined === 0) return 'Has no flags.';
  if (broken) return `Defines ${plural(entry.defined, 'flag')}.`;
  return (
    <>
      {entry.overridden.length > 0 && (
        <>
          Overridden nearer: <OverriddenList items={entry.overridden} here={here} />.
        </>
      )}
      {entry.overridden.length > 0 && entry.hidden.length > 0 && ' '}
      {entry.hidden.length > 0 && (
        <>
          Hidden by a seal: <SealedList items={entry.hidden} />.
        </>
      )}
    </>
  );
};

/** The flags a parent chamber serves here, read only, and the ones it defines that are overridden nearer. */
const ParentGroup = ({
  entry,
  here,
  catalog,
  matches,
  onOverride,
}: { entry: LayerEntry } & Pick<Props, 'here' | 'catalog' | 'matches' | 'onOverride'>) => {
  const shown = matches ? entry.served.filter((served) => matches(served.name, served)) : entry.served;
  if (shown.length === 0) return null;

  const detailActions = (served: Served) => (
    <p>
      {!isKnownType(served.flag) ? (
        'To change it, update this server.'
      ) : served.sealedBy ? (
        <>
          <Name>{served.sealedBy}</Name> seals <Name>{served.name}</Name>, so this chamber can&rsquo;t override it. To
          change it, edit it in <PathLink path={served.sealedBy} />.
        </>
      ) : (
        <>
          To change it everywhere it is served, edit it in <PathLink path={served.source} />.
          {onOverride && (
            <>
              {' '}
              Overriding it copies this definition into <Name>{here}</Name> for editing. After you save, changes to it
              in <Name>{served.source}</Name> no longer reach this chamber.
            </>
          )}
        </>
      )}
    </p>
  );
  return (
    <section aria-label={`From ${entry.path}`}>
      <GroupHeading shown={shown.length} total={entry.served.length}>
        From <PathLink path={entry.path} />
      </GroupHeading>
      <FlagTable label={`Flags inherited from ${entry.path}`}>
        {shown.map((served) => (
          <FlagRow
            key={served.name}
            name={served.name}
            flag={served.flag}
            served={served}
            here={here}
            catalog={catalog}
            actions={
              onOverride &&
              !served.sealedBy &&
              isKnownType(served.flag) && (
                <Button
                  size="xs"
                  color="light"
                  aria-label={`Override ${served.name}`}
                  onClick={() => onOverride(served.name, served.flag)}
                >
                  Override
                </Button>
              )
            }
            detailActions={detailActions(served)}
          />
        ))}
      </FlagTable>
      {!matches && entry.overridden.length > 0 && (
        <p className="border-t border-line py-3 text-sm text-slate">
          Also defines, overridden nearer: <OverriddenList items={entry.overridden} here={here} />
        </p>
      )}
      {!matches && entry.hidden.length > 0 && (
        <p className="border-t border-line py-3 text-sm text-slate">
          Also defines, hidden by a seal: <SealedList items={entry.hidden} />
        </p>
      )}
    </section>
  );
};

/** Retries loading the lineage, disabled while it runs. */
const RetryButton = ({ onRetry }: { onRetry: Props['onRetry'] }) => {
  const [retrying, setRetrying] = useState(false);
  return (
    <Button
      size="xs"
      color="light"
      disabled={retrying}
      onClick={() => {
        setRetrying(true);
        void onRetry().finally(() => setRetrying(false));
      }}
    >
      Retry
    </Button>
  );
};

/**
 * The flags a chamber inherits, read only, grouped by the parent chamber that serves each one, nearest first, then
 * each ancestor that serves nothing here and why.
 */
export const InheritedSection = ({ here, prov, loadError, onRetry, catalog, matches, onOverride }: Props) => {
  const broken = prov?.inherited === null;
  const stack = prov?.inheritable ? prov.stack : [];
  const others = matches ? [] : stack.filter((entry) => !isGroup(entry));

  return (
    <>
      {loadError && (
        <Alert color="warning">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <span>Couldn&rsquo;t load the parent chambers: {loadError.message}</span>
            <RetryButton onRetry={onRetry} />
          </div>
        </Alert>
      )}
      {prov && !prov.inheritable && (
        <p className="text-sm text-slate">
          This server doesn&rsquo;t apply inheritance, so this chamber serves only its own flags. Flags in parent
          chambers are not served here.
        </p>
      )}
      {stack.filter(isGroup).map((entry) => (
        <ParentGroup
          key={entry.path}
          entry={entry}
          here={here}
          catalog={catalog}
          matches={matches}
          onOverride={onOverride}
        />
      ))}
      {others.length > 0 && (
        <section aria-labelledby="other-parents-heading">
          <GroupHeading id="other-parents-heading">
            {broken ? 'Parent chambers' : 'Parents that serve nothing here'}
          </GroupHeading>
          <ul className="flex flex-col gap-1.5 py-3 text-sm">
            {others.map((entry) => (
              <li key={entry.path} className="grid gap-x-7 lg:grid-cols-[minmax(0,300px)_minmax(0,1fr)]">
                <span>
                  <PathLink path={entry.path} />
                </span>{' '}
                <span className="text-slate">{reasonFor(entry, here, broken)}</span>
              </li>
            ))}
          </ul>
        </section>
      )}
    </>
  );
};
