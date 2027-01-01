import { Fragment, useId, useState } from 'react';
import { Catalog, Flag } from '../models/response';
import { summarizeConstraints } from '../utils/constraints';
import { describeDefinition, same, sayValue } from '../utils/describe';
import { isKnownType, rulesOf, targetingPaused } from '../utils/flags';
import { aboutOf, Served } from '../utils/provenance';
import { plural } from '../utils/strings';
import { ChamberRef, Name, PathLink } from './ChamberName';
import { Chevron } from './Chevron';
import { FlagDrawing } from './FlagDrawing';

/** Rows share the table's column tracks, so every flag drawing starts at the same place. */
const ROW = 'grid grid-cols-subgrid col-span-full';

/** A list of flags; rows are FlagRows. Its column headers are for screen readers: each part of a row reads by itself. */
export const FlagTable = ({
  label,
  labelledBy,
  children,
}: {
  label?: string;
  labelledBy?: string;
  children: React.ReactNode;
}) => (
  <div
    role="table"
    aria-label={label}
    aria-labelledby={labelledBy}
    className="grid grid-cols-[minmax(0,1fr)_auto] gap-x-3 lg:grid-cols-[minmax(0,300px)_minmax(0,1fr)_auto] lg:gap-x-7"
  >
    <div role="row" className="sr-only">
      <span role="columnheader">Flag</span>
      <span role="columnheader">Serves</span>
      <span role="columnheader">Actions</span>
    </div>
    <div role="rowgroup" className={ROW}>
      {children}
    </div>
  </div>
);

/** What the definition a flag overrides is. */
const Overrides = ({ served }: { served: Served }) => {
  const [{ path, flag: was }] = served.overrides;
  const now = served.flag;
  if (same(now, was)) {
    return (
      <span title={`Changes to it in ${path} no longer reach this chamber.`}>
        Overrides <Name>{path}</Name> with the same definition
      </span>
    );
  }
  if (!isKnownType(was)) {
    return (
      <span>
        Overrides <Name>{path}</Name>, whose type this server doesn&rsquo;t know ({was.type})
      </span>
    );
  }
  const rules = rulesOf(was).length;
  const paused = targetingPaused(was);
  const looksSame =
    was.type === now.type &&
    same(was.value, now.value) &&
    rules === rulesOf(now).length &&
    paused === targetingPaused(now);
  return (
    <span title={`Replaces ${path}'s definition entirely: its default and all of its rules.`}>
      Overrides <Name>{path}</Name>, which serves <Name>{sayValue(was.value)}</Name>
      {was.type !== now.type && ` (${was.type})`}
      {rules > 0 && ` with ${plural(rules, paused ? 'paused rule' : 'rule')}`}
      {looksSame && ' (rules differ)'}
    </span>
  );
};

/** The chambers that define a flag, nearest first, and what each one's definition is. */
const DefinitionChain = ({ served, here, catalog }: { served: Served; here: string; catalog: Catalog }) => {
  const servedHere = served.source === here;
  return (
    <div className="flex flex-col gap-1.5">
      <p>Defined in these chambers, nearest first:</p>
      <ol className="flex flex-col gap-2">
        <li className="flex flex-col gap-x-3 sm:flex-row">
          <span className="shrink-0 sm:w-40">{servedHere ? 'This chamber' : <PathLink path={served.source} />}</span>
          <span>This definition is served here</span>
        </li>
        {served.overrides.map(({ path, flag }) => (
          <li key={path} className="flex flex-col gap-x-3 sm:flex-row">
            <span className="shrink-0 sm:w-40">
              <PathLink path={path} />
            </span>
            <div className="flex flex-col">
              <span>
                Overridden by <ChamberRef path={served.source} here={here} />
              </span>
              {describeDefinition(flag, catalog).map((line) => (
                <span key={line} className="text-slate">
                  {line}
                </span>
              ))}
              {flag.type !== served.flag.type && <span>Type differs: {flag.type}.</span>}
            </div>
          </li>
        ))}
      </ol>
    </div>
  );
};

/** The chambers whose definitions a sealed flag's seal hides, nearest first. */
const HiddenDefinitions = ({ served, here, catalog }: { served: Served; here: string; catalog: Catalog }) => (
  <div className="flex flex-col gap-1.5">
    <p>
      Its seal hides the definitions these chambers saved before it, so they serve this one instead. Those definitions
      can be deleted but not changed:
    </p>
    <ul className="flex flex-col gap-1">
      {served.hidden.map(({ path, flag }) => (
        <li key={path} className="flex flex-col gap-x-3 sm:flex-row">
          <span className="shrink-0 sm:w-40">{path === here ? 'This chamber' : <PathLink path={path} />}</span>
          <div className="flex flex-col text-slate">
            {describeDefinition(flag, catalog).map((line) => (
              <span key={line}>{line}</span>
            ))}
            {flag.type !== served.flag.type && <span>Type differs: {flag.type}.</span>}
          </div>
        </li>
      ))}
    </ul>
  </div>
);

/** The constraints that bind a flag's definition, in plain language: its own, then each it overrides, nearest first. */
const boundsOf = (flag: Flag, served: Served | undefined, here: string) =>
  [{ path: served?.source ?? here, flag }, ...(served?.overrides ?? [])].flatMap(({ path, flag: def }) =>
    def.constraints ? [{ value: summarizeConstraints(def.constraints, def.type), from: path }] : []
  );

const LIFECYCLE_LABELS: Record<string, string> = {
  temporary: 'Temporary: meant to be removed once it has served its purpose',
  permanent: 'Permanent: meant to stay',
};

/** "Owned by payments, temporary": who a flag belongs to and how long it is meant to live. */
const Belongs = ({ owner, lifecycle }: { owner?: string; lifecycle?: string }) => {
  if (!owner && !lifecycle) return null;
  return (
    <p className="text-sm text-slate [overflow-wrap:anywhere]">
      {owner && `Owned by ${owner}`}
      {owner && lifecycle && ', '}
      {lifecycle && (
        <span className={owner ? '' : 'inline-block first-letter:uppercase'} title={LIFECYCLE_LABELS[lifecycle]}>
          {lifecycle}
        </span>
      )}
    </p>
  );
};

/**
 * One flag: what it is and where it comes from, and what it serves, drawn as a flag. The key opens the flag's details:
 * its definition in full and, when it overrides other chambers' definitions, each of them. A row followed by its
 * details panel forms two table rows.
 */
export const FlagRow = ({
  name,
  flag,
  served,
  here,
  catalog,
  hiddenBy,
  actions,
  detailActions,
}: {
  name: string;
  flag: Flag;
  /** Where the flag is served from, when the server reported it. */
  served?: Served;
  /** The path of the chamber being viewed. */
  here: string;
  catalog: Catalog;
  /**
   * The parent that seals the flag, when this row is the chamber's own definition of it: the definition is not
   * served.
   */
  hiddenBy?: string;
  /** Controls at the end of the row. */
  actions?: React.ReactNode;
  detailActions?: React.ReactNode;
}) => {
  const [open, setOpen] = useState(false);
  const panelId = useId();
  const paused = targetingPaused(flag);
  const overridden = served?.overrides[0]?.path;
  const source = served?.source ?? here;
  const description = aboutOf(flag, served, 'description');
  const owner = aboutOf(flag, served, 'owner');
  const lifecycle = aboutOf(flag, served, 'lifecycle');
  const bounds = open ? boundsOf(flag, served, here) : [];
  const details = [
    { term: 'Type', about: [{ value: flag.type, from: source }] },
    { term: 'Description', about: description ? [description] : [] },
    { term: 'Owner', about: owner ? [owner] : [] },
    {
      term: 'Lifecycle',
      about: lifecycle ? [{ ...lifecycle, value: LIFECYCLE_LABELS[lifecycle.value] ?? lifecycle.value }] : [],
    },
    { term: 'Allowed values', about: bounds },
  ].filter((d) => d.about.length > 0);
  /** "(from /path/)" after what a flag says about itself when another definition says it. */
  const from = (path?: string) =>
    path && (
      <span className="text-slate">
        {' '}
        (from <Name>{path}</Name>)
      </span>
    );
  return (
    <>
      <div role="row" className={`${ROW} items-start gap-y-2.5 border-t border-line py-4 first:border-t-0`}>
        <div role="cell" className="flex min-w-0 flex-col gap-0.5">
          <button
            type="button"
            aria-expanded={open}
            aria-controls={panelId}
            onClick={() => setOpen(!open)}
            className="group flex w-fit max-w-full cursor-pointer items-start gap-1 rounded text-left text-[17px] leading-snug font-semibold underline-offset-3 hover:underline"
          >
            <span className="min-w-0 [overflow-wrap:anywhere]">{name}</span>
            <span className="sr-only"> details</span>
            <Chevron open={open} />
          </button>
          {description && (
            <p className="line-clamp-2 text-sm text-slate [overflow-wrap:anywhere]" title={description.value}>
              {description.value}
            </p>
          )}
          <Belongs owner={owner?.value} lifecycle={lifecycle?.value} />
          {hiddenBy ? (
            <p className="text-sm" title={`${hiddenBy}'s definition is served here instead of this one.`}>
              Not served, because <Name>{hiddenBy}</Name> seals it
            </p>
          ) : (
            <>
              {overridden && (
                <p className="text-sm">
                  <Overrides served={served} />
                </p>
              )}
              {flag.sealed && (
                <p className="text-sm">
                  {source === here ? (
                    <>Sealed, so chambers below can&rsquo;t override it</>
                  ) : (
                    <>
                      Sealed by <Name>{source}</Name>, so it can&rsquo;t be overridden here
                    </>
                  )}
                </p>
              )}
            </>
          )}
        </div>
        <div role="cell" className="order-last col-span-full lg:order-none lg:col-span-1">
          <FlagDrawing name={name} flag={flag} catalog={catalog} />
        </div>
        <div role="cell" className="flex justify-end gap-1.5">
          {actions}
        </div>
      </div>
      {/* The row stays for aria-controls; its contents are built only when opened. */}
      <div role="row" id={panelId} hidden={!open} className="col-span-full">
        {open && (
          <div role="cell" aria-colspan={3} className="mb-5 flex flex-col gap-3 rounded bg-fog px-5 py-4 text-sm">
            <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-4 gap-y-1">
              {details.map(({ term, about }) => (
                <Fragment key={term}>
                  <dt className="text-slate">{term}</dt>
                  <dd className="flex flex-col">
                    {about.map((a) => (
                      <span key={a.from ?? ''} className="whitespace-pre-line [overflow-wrap:anywhere]">
                        {a.value}
                        {a.from !== source && from(a.from)}
                      </span>
                    ))}
                  </dd>
                </Fragment>
              ))}
            </dl>
            <div className="flex flex-col [overflow-wrap:anywhere]">
              {describeDefinition(flag, catalog).map((line) => (
                <span key={line}>{line}</span>
              ))}
            </div>
            {hiddenBy && (
              <p>
                Not served: <PathLink path={hiddenBy} /> seals <Name>{name}</Name>, so its definition is served here
                instead. This definition was saved before the seal. It can be deleted, but not changed.
              </p>
            )}
            {flag.sealed && !hiddenBy && (
              <p>
                Sealed: chambers below <ChamberRef path={source} here={here} /> can&rsquo;t override it.
              </p>
            )}
            {paused && !hiddenBy && !flag.sealed && (
              <p>
                Chambers below <ChamberRef path={source} here={here} /> that override <Name>{name}</Name> still serve
                their own definitions. Seal it to serve this one everywhere below.
              </p>
            )}
            {served && served.overrides.length > 0 && <DefinitionChain served={served} here={here} catalog={catalog} />}
            {served && served.hidden.length > 0 && <HiddenDefinitions served={served} here={here} catalog={catalog} />}
            {served && served.source === here && overridden && (
              <p>
                If you delete it here, this chamber serves <Name>{overridden}</Name>&rsquo;s definition again.
              </p>
            )}
            {detailActions}
          </div>
        )}
      </div>
    </>
  );
};
