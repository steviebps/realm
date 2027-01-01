import { useCallback, useDeferredValue, useMemo, useState } from 'react';
import { Alert, Button, Dropdown, DropdownItem, Select, Spinner, TextInput } from 'flowbite-react';
import { HiDotsHorizontal } from 'react-icons/hi';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { ConflictError, ForbiddenError, getCatalog, getChamber, getRevision, saveChamber } from '../api';
import { Flag, Lifecycle } from '../models/response';
import { parentBounds } from '../utils/constraints';
import { diffChambers } from '../utils/describe';
import { AddFlag } from './AddFlag';
import { Name, PathLink } from './ChamberName';
import { ConfirmChange } from './ConfirmChange';
import { FlagEditor } from './FlagEditor/FlagEditor';
import {
  changes,
  checkAdd,
  confirm as confirmChange,
  overrideSeed,
  propose as proposeChange,
  rowActions,
  type Proposal,
} from '../utils/chamberSession';
import { defaultValueFor, isKnownType, rulesOf } from '../utils/flags';
import { ancestorsOf } from '../utils/path';
import { aboutOf, get, provenance, type Provenance, type Served } from '../utils/provenance';
import { messageOf, plural } from '../utils/strings';
import { FlagLegend } from './FlagDrawing';
import { GroupHeading } from './GroupHeading';
import { HistoryDrawer } from './HistoryDrawer';
import { FlagRow, FlagTable } from './FlagTable';
import { InheritedSection } from './InheritedSection';
import { useSession } from '../session';
import { canEditAt } from '../utils/access';

/** Attribute names suggested in the editor, in addition to catalog and in-use names. */
const CONVENTIONAL_ATTRIBUTES = [
  'key',
  'tenantId',
  'locationId',
  'environment',
  'service',
  'region',
  'version',
  'buildSha',
];

const attributesIn = (flags: Flag[]) =>
  flags.flatMap((f) =>
    rulesOf(f).flatMap((r) => [...(r.clauses ?? []).map((c) => c.attribute), r.rollout?.bucketBy ?? ''])
  );

const seedsIn = (flags: Flag[]) => flags.flatMap((f) => rulesOf(f).map((r) => r.rollout?.seed ?? ''));

/** Says that the user may not read the chamber at path, and links the chambers they may read. */
const NoAccess = ({ path }: { path: string }) => {
  const readable = useSession().user?.paths ?? [];
  return (
    <div className="flex flex-col gap-2 text-slate">
      <p>
        You don&rsquo;t have access to <Name>{path}</Name>.
      </p>
      {readable.length > 0 && (
        <>
          <p>You have access to the chambers at and beneath:</p>
          <ul className="flex flex-col gap-1">
            {readable.map((entry) => (
              <li key={entry.path}>
                <PathLink path={entry.path} /> ({entry.role})
              </li>
            ))}
          </ul>
        </>
      )}
    </div>
  );
};

/** What the chamber serves, counted; or, when that is unknown, what it defines. */
const summaryOf = (own: Record<string, Flag>, prov: Provenance | null) => {
  const defined = Object.keys(own).length;
  if (!prov?.inherited) return `Defines ${plural(defined, 'flag')}.`;
  const here = Object.keys(prov.own).length;
  const inherited = Object.keys(prov.inherited).length;
  const total = here + inherited;
  if (total === 0) return 'Serves no flags yet.';
  if (inherited === 0) return `Serves ${plural(total, 'flag')}, all defined here.`;
  if (here === 0) return `Serves ${plural(total, 'flag')}, all inherited.`;
  return `Serves ${plural(total, 'flag')}: ${here} defined here and ${inherited} inherited.`;
};

/** The flags of the chamber at path, its own and those it inherits, and every way to change its own. */
export const ChamberView = ({ path }: { path: string }) => {
  const queryClient = useQueryClient();
  const me = useSession();
  const canEdit = canEditAt(me, path);
  const { data, isLoading, error, refetch } = useQuery({
    queryKey: ['chamber', path],
    queryFn: () => getChamber(path),
  });
  const { data: catalog = {} } = useQuery({ queryKey: ['catalog'], queryFn: getCatalog });
  const [editing, setEditing] = useState<{ name: string; flag: Flag; isNew: boolean } | null>(null);
  const [proposal, setProposal] = useState<Proposal | null>(null);
  const [historyOpen, setHistoryOpen] = useState(false);
  const [restoreError, setRestoreError] = useState<string | undefined>();
  const [adding, setAdding] = useState(false);
  const [search, setSearch] = useState('');
  // the rows may lag behind what is typed, so that typing stays quick over many flags
  const sought = useDeferredValue(search);
  const [lifecycleFilter, setLifecycleFilter] = useState<Lifecycle | 'unset' | ''>('');
  // lineage is only set once its shape is checked, so layers[0] exists. Memoized so that typing in the
  // form doesn't hand every flag row new provenance objects.
  const lineage = data?.lineage ?? null;
  const prov = useMemo(() => (lineage ? provenance(lineage) : null), [lineage]);
  const override = useCallback(
    (name: string, flag: Flag) => setEditing({ name, flag: overrideSeed(flag), isNew: true }),
    []
  );

  if (isLoading) return <Spinner aria-label="Loading chamber" size="lg" />;
  if (error instanceof ForbiddenError) return <NoAccess path={path} />;
  if (error instanceof Error) return <p className="text-red">{error.message}</p>;
  if (!data?.own) {
    return (
      <p className="text-slate">
        There is no chamber at this path yet.{canEdit && ' Use “New chamber” to create one beneath it.'}
      </p>
    );
  }

  const own = data.own;
  const allNames = Object.keys(own.rules).sort();
  // the server refuses to save a chamber that holds any of these, whichever flag the change is to
  const unknown = allNames.filter((name) => !isKnownType(own.rules[name]));
  const canSave = canEdit && unknown.length === 0;
  const here = lineage?.layers[0].path ?? path;
  const hasParents = ancestorsOf(here).length > 0;
  // a flag without a lifecycle of its own has that of the definition it overrides, as its row shows
  const lifecycleOf = (flag: Flag, served?: Served) => aboutOf(flag, served, 'lifecycle')?.value;
  const hasLifecycles =
    allNames.some((name) => lifecycleOf(own.rules[name], get(prov?.own, name)) !== undefined) ||
    Object.values(prov?.inherited ?? {}).some((served) => lifecycleOf(served.flag, served) !== undefined);
  const query = sought.trim().toLowerCase();
  const filtering = query !== '' || (hasLifecycles && lifecycleFilter !== '');
  const matches = (name: string, flag: Flag, served?: Served) => {
    const text = [name, aboutOf(flag, served, 'description')?.value, aboutOf(flag, served, 'owner')?.value];
    if (query && !text.some((t) => t?.toLowerCase().includes(query))) return false;
    if (!hasLifecycles || lifecycleFilter === '') return true;
    return (lifecycleOf(flag, served) ?? 'unset') === lifecycleFilter;
  };
  const ownNames = allNames.filter((name) => matches(name, own.rules[name], get(prov?.own, name)));
  const noMatch =
    ownNames.length === 0 && !Object.values(prov?.inherited ?? {}).some((s) => matches(s.name, s.flag, s));
  const inheritedFlags = Object.values(prov?.inherited ?? {}).map((s) => s.flag);
  const attributes = Array.from(
    new Set(
      [
        ...CONVENTIONAL_ATTRIBUTES,
        ...Object.keys(catalog),
        ...attributesIn([...Object.values(own.rules), ...inheritedFlags]),
      ].filter(Boolean)
    )
  ).sort();
  const seeds = Array.from(new Set(seedsIn([...Object.values(own.rules), ...inheritedFlags]).filter(Boolean))).sort();
  const propose = (title: string, apply: Proposal['apply']) => setProposal(proposeChange(data, title, apply));

  const confirm = async () => {
    if (!proposal) return;
    setProposal({ ...proposal, saving: true, error: undefined });
    const result = await confirmChange(proposal, {
      save: (chamber, etag) => saveChamber(path, chamber, etag),
      load: () => getChamber(path),
      isConflict: (err) => err instanceof ConflictError,
      messageOf,
    });
    if (!result.saved) {
      if (result.reloaded) queryClient.setQueryData(['chamber', path], result.reloaded);
      setProposal(result.proposal);
      return;
    }
    setProposal(null);
    setEditing(null);
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['chamber', path] }),
      queryClient.invalidateQueries({ queryKey: ['history', path] }),
    ]);
  };

  const restore = async (revision: number) => {
    setRestoreError(undefined);
    try {
      const rev = await getRevision(path, revision);
      if (!rev.chamber) {
        setRestoreError(`Revision #${revision} has no chamber to restore.`);
        return;
      }
      setHistoryOpen(false);
      propose(`Restore revision #${revision}`, changes.replace(rev.chamber));
    } catch (err) {
      setRestoreError(`Could not load revision #${revision}: ${messageOf(err)}`);
    }
  };

  return (
    <div className="flex flex-col gap-7">
      <p className="text-slate">{summaryOf(own.rules, prov)}</p>
      {lineage?.error !== undefined && (
        <Alert color="failure">
          <span className="font-semibold">Clients can&rsquo;t load this chamber.</span> The server can&rsquo;t build the
          flags it serves: {lineage.error}. Running SDKs keep their last good copy. SDKs that start now, and evaluation
          requests for this path, fail until this is fixed.
        </Alert>
      )}
      {canEdit && unknown.length > 0 && (
        <Alert color="warning" className="[overflow-wrap:anywhere]">
          This server can&rsquo;t save changes to this chamber while it has flags of a type the server doesn&rsquo;t
          know: {unknown.join(', ')}. Update the server{unknown.length === 1 && `, or delete ${unknown[0]},`} to change
          the chamber.
        </Alert>
      )}
      <div className="flex flex-col gap-3">
        <div className="flex flex-wrap items-center gap-2.5">
          <TextInput
            type="search"
            sizing="sm"
            className="w-full sm:w-68"
            aria-label="Find a flag"
            placeholder="Find a flag"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
          />
          {hasLifecycles && (
            <Select
              sizing="sm"
              aria-label="Show flags by lifecycle"
              value={lifecycleFilter}
              onChange={(e) => setLifecycleFilter(e.target.value as typeof lifecycleFilter)}
            >
              <option value="">All lifecycles</option>
              <option value="temporary">Temporary</option>
              <option value="permanent">Permanent</option>
              <option value="unset">Lifecycle not set</option>
            </Select>
          )}
          <Button
            size="sm"
            color="light"
            className="sm:ml-auto"
            onClick={() => {
              setRestoreError(undefined);
              setHistoryOpen(true);
            }}
          >
            History
          </Button>
          {canSave && !adding && (
            <Button size="sm" onClick={() => setAdding(true)}>
              Add flag
            </Button>
          )}
        </div>
        {canSave && adding && (
          <AddFlag
            check={(typed) => checkAdd(own, prov, typed)}
            onCancel={() => setAdding(false)}
            onContinue={(name, type) => {
              setAdding(false);
              setEditing({ name, flag: { type, value: defaultValueFor(type) }, isNew: true });
            }}
          />
        )}
      </div>

      {filtering && noMatch && (
        <p className="text-slate">
          No flags here match.{' '}
          <button
            type="button"
            className="link text-ink"
            onClick={() => {
              setSearch('');
              setLifecycleFilter('');
            }}
          >
            Show every flag
          </button>
        </p>
      )}

      {!(filtering && ownNames.length === 0) && (
        <section aria-labelledby="flags-heading">
          <GroupHeading id="flags-heading" shown={ownNames.length} total={allNames.length}>
            Defined here
          </GroupHeading>
          {allNames.length === 0 ? (
            <p className="py-4 text-slate">
              No flags in this chamber yet.{canEdit && ' Add one, or override one it inherits.'}
            </p>
          ) : (
            <FlagTable labelledBy="flags-heading">
              {ownNames.map((name) => {
                const flag = own.rules[name];
                // a definition saved before a parent sealed the flag is not served, and the server refuses changes
                const { hiddenBy, editable, pausable, paused } = rowActions(own, prov, name);
                return (
                  <FlagRow
                    key={name}
                    name={name}
                    flag={flag}
                    served={get(prov?.own, name)}
                    here={here}
                    catalog={catalog}
                    hiddenBy={hiddenBy}
                    actions={
                      (canSave || (canEdit && unknown.length === 1 && unknown[0] === name)) && (
                        <>
                          {canSave && editable && (
                            <Button
                              size="xs"
                              color="light"
                              aria-label={`Edit ${name}`}
                              onClick={() => setEditing({ name, flag, isNew: false })}
                            >
                              Edit
                            </Button>
                          )}
                          <Dropdown
                            size="xs"
                            color="light"
                            arrowIcon={false}
                            placement="bottom-end"
                            aria-label={`More actions for ${name}`}
                            label={<HiDotsHorizontal aria-hidden="true" />}
                          >
                            {pausable && (
                              <DropdownItem
                                title={
                                  paused
                                    ? 'Turn targeting back on: apply its rules again.'
                                    : 'Turn targeting off: every context gets the default, and the rules are kept.'
                                }
                                onClick={() =>
                                  propose(
                                    `${paused ? 'Resume' : 'Pause'} targeting for ${name}`,
                                    changes.pause(name, !paused)
                                  )
                                }
                              >
                                {paused ? 'Resume' : 'Pause'} targeting
                              </DropdownItem>
                            )}
                            <DropdownItem
                              className="text-red"
                              onClick={() => propose(`Delete ${name}`, changes.remove(name))}
                            >
                              Delete
                            </DropdownItem>
                          </Dropdown>
                        </>
                      )
                    }
                  />
                );
              })}
            </FlagTable>
          )}
        </section>
      )}

      {hasParents && (
        <InheritedSection
          here={here}
          prov={prov}
          loadError={data.lineageError}
          onRetry={refetch}
          catalog={catalog}
          matches={filtering ? (name, served) => matches(name, served.flag, served) : undefined}
          onOverride={canSave ? override : undefined}
        />
      )}

      {!noMatch && (
        <footer className="flex flex-col gap-2 pt-2">
          <FlagLegend />
          {prov?.inheritable && hasParents && (
            <p className="max-w-[75ch] text-sm text-slate">
              A chamber serves the flags its parents define too. The nearest definition wins, unless a parent farther up
              seals the flag.
            </p>
          )}
        </footer>
      )}

      {editing && !proposal && (
        <FlagEditor
          name={editing.name}
          flag={editing.flag}
          catalog={catalog}
          attributes={attributes}
          seeds={seeds}
          parentBounds={parentBounds(lineage, editing.name, editing.flag.type)}
          onCancel={() => setEditing(null)}
          onReview={(flag) => {
            // Keep the draft so cancelling the confirmation returns to it.
            setEditing({ ...editing, flag });
            propose(`${editing.isNew ? 'Add' : 'Update'} ${editing.name}`, changes.put(editing.name, flag));
          }}
        />
      )}

      {proposal && (
        <ConfirmChange
          title={proposal.title}
          changes={diffChambers(proposal.base.own, proposal.after, catalog, proposal.base.nullFlags)}
          saving={proposal.saving}
          rebased={proposal.rebased}
          overwrites={proposal.overwrites}
          error={proposal.error}
          onCancel={() => setProposal(null)}
          onConfirm={() => void confirm()}
        />
      )}

      <HistoryDrawer
        path={path}
        open={historyOpen}
        onClose={() => setHistoryOpen(false)}
        error={restoreError}
        onRestore={canEdit ? (revision) => void restore(revision) : undefined}
      />
    </div>
  );
};
