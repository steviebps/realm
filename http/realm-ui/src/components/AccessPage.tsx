import { useState, type ReactNode } from 'react';
import { Alert, Badge, Button, Modal, ModalBody, ModalFooter, ModalHeader, Spinner } from 'flowbite-react';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { invalidateAccess, useAccessLog } from '../accessQueries';
import { confirmAccessLog, repairAccessLog } from '../api';
import type { AccessLogEntry, AccessLogProblem, AccessSettings } from '../models/response';
import { useSession } from '../session';
import { describeEntry, describeGrant, describeProvider } from '../utils/accessLog';
import { GrantsSection } from './GrantsSection';
import { KeyBadges } from './KeyBadges';
import { Notice } from './Notice';

/** The Access page: the grants and the access log, for administrators of a server with sign-in. */
export const AccessPage = () => {
  const me = useSession();
  const notice = !me.authEnabled
    ? 'This server has no sign-in, so it keeps no access log.'
    : !me.isAdmin
      ? 'Only administrators can see the access log.'
      : null;
  return (
    <div className="flex flex-col gap-4">
      <h1 className="text-2xl font-medium tracking-tight sm:text-3xl">Access</h1>
      {notice ? (
        <p className="text-gray-600 dark:text-gray-400">{notice}</p>
      ) : (
        <>
          <GrantsSection />
          <section aria-labelledby="access-log-heading" className="flex flex-col gap-4">
            <h2 id="access-log-heading" className="text-xl font-medium">
              Access log
            </h2>
            <AccessLog />
          </section>
        </>
      )}
    </div>
  );
};

/**
 * The access log, newest first, a page at a time, with why it failed its checks and a way to repair it, and the
 * entries a fallback key signed, with a way to confirm them.
 */
const AccessLog = () => {
  const log = useAccessLog();

  if (log.error instanceof Error) {
    return <Alert color="failure">Could not read the access log: {log.error.message}</Alert>;
  }
  if (!log.data) {
    return <Spinner aria-label="Loading the access log" />;
  }
  const [first] = log.data.pages;
  const entries = log.data.pages.flatMap((page) => page.entries);

  return (
    <>
      <p className="max-w-3xl text-sm text-gray-600 dark:text-gray-400">
        Every change to who can use realm, newest first: API keys created and revoked, grants added and removed, and the
        access settings of each config loaded. API keys and stored grants are whatever this log says. A server ignores
        an entry that fails its signature or its place in the log, and every entry after it.
      </p>
      {first.problem && <ProblemAlert problem={first.problem} />}
      {first.awaitingConfirmation && !first.problem && (
        <Notice>
          Entries since the newest checkpoint were signed with a fallback key (<code>auth.fallbackSecrets</code>), so
          the server secret was rotated, or leaked. Review them, and the API keys and grants as they stand, then confirm
          them, which signs a checkpoint with this server&apos;s key; then remove the fallback secret. <ConfirmButton />
        </Notice>
      )}
      <p className="text-xs text-gray-500 dark:text-gray-400">
        {first.newest.seq > 0 && (
          <>
            Newest entry this server applied: #{first.newest.seq}, hash{' '}
            <code className="break-all">{first.newest.hash}</code>.{' '}
          </>
        )}
        This server signs with key <code>{first.signingKey}</code>.
      </p>
      {entries.length === 0 ? (
        <p className="text-gray-500 dark:text-gray-400">No access changes yet.</p>
      ) : (
        <div className="overflow-x-auto rounded-lg border border-gray-200 dark:border-gray-700">
          <table aria-label="Access log" className="w-full text-left text-sm">
            <thead className="bg-gray-50 text-xs text-gray-600 uppercase dark:bg-gray-800 dark:text-gray-400">
              <tr>
                <th className="px-3 py-2">Entry</th>
                <th className="px-3 py-2">When</th>
                <th className="px-3 py-2">Who</th>
                <th className="px-3 py-2">What</th>
                <th className="px-3 py-2">Signature</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-gray-200 dark:divide-gray-700">
              {entries.map((entry) => (
                <EntryRow key={entry.seq} entry={entry} />
              ))}
            </tbody>
          </table>
        </div>
      )}
      {log.hasNextPage && (
        <div>
          <Button size="sm" color="light" disabled={log.isFetchingNextPage} onClick={() => void log.fetchNextPage()}>
            Older entries
          </Button>
        </div>
      )}
    </>
  );
};

/** Why the log failed its checks, what that means until it is fixed, and (unless it is a rollback) the repair. */
const ProblemAlert = ({ problem }: { problem: AccessLogProblem }) => (
  <Alert color="failure">
    <div className="flex flex-col gap-2">
      <p className="font-medium">The access log failed its checks</p>
      <p>{problem.message}.</p>
      {problem.reason === 'rollback' ? (
        <p>
          This server keeps the newer log it read, and refuses changes to API keys and grants, until it restarts. Once
          storage holds the log as it should be, restart every server.
        </p>
      ) : (
        <>
          <p>
            Until an admin repairs it, this server ignores entry {problem.seq} and every entry after it, and refuses
            changes to API keys and grants.
          </p>
          <RepairButton problem={problem} />
        </>
      )}
    </div>
  </Alert>
);

/**
 * A button for an admin's checkpoint of the log, a repair or a confirmation: it opens a dialog saying what the
 * checkpoint does, which writes it once the admin agrees, then reads again what the log decides.
 */
const CheckpointButton = ({
  action,
  color,
  className,
  title,
  write,
  children,
}: {
  /** The button's label, and the dialog's. */
  action: string;
  color: 'failure' | 'warning';
  className?: string;
  title: string;
  write: () => Promise<AccessLogEntry>;
  /** What the checkpoint does. */
  children: ReactNode;
}) => {
  const queryClient = useQueryClient();
  const [open, setOpen] = useState(false);
  const checkpoint = useMutation({
    mutationFn: write,
    onSuccess: () => {
      setOpen(false);
      // the keys and grants a repair discarded are as they were
      invalidateAccess(queryClient);
      // the banner reads the problem from who is signed in
      void queryClient.invalidateQueries({ queryKey: ['me'] });
    },
  });
  const cancel = () => {
    setOpen(false);
    checkpoint.reset();
  };
  return (
    <>
      <Button size="xs" color={color} className={className} onClick={() => setOpen(true)}>
        {action}…
      </Button>
      <Modal show={open} size="lg" onClose={checkpoint.isPending ? () => undefined : cancel}>
        <ModalHeader>{title}</ModalHeader>
        <ModalBody>
          <div className="flex flex-col gap-3 text-sm">
            {children}
            {checkpoint.error && <Alert color="failure">{checkpoint.error.message}</Alert>}
          </div>
        </ModalBody>
        <ModalFooter>
          <Button color={color} disabled={checkpoint.isPending} onClick={() => checkpoint.mutate()}>
            {checkpoint.isPending && <Spinner size="sm" className="mr-2" />}
            {action}
          </Button>
          <Button color="light" disabled={checkpoint.isPending} onClick={cancel}>
            Cancel
          </Button>
        </ModalFooter>
      </Modal>
    </>
  );
};

/** Repairs the log, once the admin agrees to what a repair discards. */
const RepairButton = ({ problem }: { problem: AccessLogProblem }) => (
  <div>
    <CheckpointButton action="Repair" color="failure" title="Repair the access log?" write={repairAccessLog}>
      <p>
        Repairing writes a signed checkpoint of what the entries before entry {problem.seq} say, and discards entry{' '}
        {problem.seq} and every entry after it, which this server already ignores: keys they created and grants they
        added stay unusable, and keys they revoked can be used again, as can grants they removed. Revoke and remove
        those again after the repair.
      </p>
      {problem.reason === 'signature' && (
        <p>
          If a previous server secret signed them, list it in <code>auth.fallbackSecrets</code> instead, and confirm
          them, which keeps what they say.
        </p>
      )}
    </CheckpointButton>
  </div>
);

/** Confirms the entries a fallback key signed, once the admin has reviewed them. */
const ConfirmButton = () => (
  <CheckpointButton
    action="Confirm"
    color="warning"
    className="mt-2"
    title="Confirm the entries a fallback key signed?"
    write={confirmAccessLog}
  >
    <p>
      Confirming writes a checkpoint of what the log says, signed with this server&apos;s key, which adopts the entries
      a fallback key signed. After it, an entry forged with that key can&apos;t be told from a real one, so revoke the
      keys and remove the grants you don&apos;t recognize first. Confirm only once every server runs with the new secret
      as <code>auth.secret</code>.
    </p>
  </CheckpointButton>
);

/** One entry of the log: its number, time, actor, what it did, and its signature. */
const EntryRow = ({ entry }: { entry: AccessLogEntry }) => (
  <tr className={entry.ignored ? 'bg-red-50 dark:bg-red-950/30' : undefined}>
    <td className="px-3 py-2 align-top font-mono">#{entry.seq}</td>
    <td className="px-3 py-2 align-top whitespace-nowrap text-gray-600 dark:text-gray-400">
      {entry.time && <time dateTime={entry.time}>{new Date(entry.time).toLocaleString()}</time>}
    </td>
    <td className="px-3 py-2 align-top break-words">{entry.actor}</td>
    <td className="px-3 py-2 align-top">
      <div className="flex flex-col gap-1">
        <div className="flex flex-wrap items-center gap-2">
          <span>{describeEntry(entry)}</span>
          {entry.ignored && (
            <Badge color="failure" title="This server ignores this entry: it, or one before it, failed its checks.">
              ignored
            </Badge>
          )}
        </div>
        {entry.key && (entry.kind === 'keyCreated' || entry.kind === 'keyRevoked') && (
          <div className="flex flex-wrap items-center gap-1 text-xs">
            <span className="font-mono text-gray-500 dark:text-gray-400">{entry.key.id}</span>
            {entry.kind === 'keyCreated' && <KeyBadges apiKey={entry.key} />}
          </div>
        )}
        {entry.config && <SettingsDetails settings={entry.config} />}
      </div>
    </td>
    <td className="px-3 py-2 align-top">
      <Signature entry={entry} />
    </td>
  </tr>
);

/**
 * Whether an entry is signed, by which key, and whether a fallback key's signature waits for confirmation; nothing for
 * an entry that cannot be read.
 */
const Signature = ({ entry }: { entry: AccessLogEntry }) => {
  if (entry.kind === 'missing' || entry.kind === 'unreadable') {
    return <span className="text-gray-400">—</span>;
  }
  if (entry.unconfirmed) {
    return (
      <Badge
        color="warning"
        title={`Signed with fallback key ${entry.signedBy ?? ''}: an admin has yet to confirm it`}
        className="w-fit"
      >
        awaiting confirmation
      </Badge>
    );
  }
  if (!entry.signedBy) {
    return (
      <Badge color="gray" className="w-fit">
        unsigned
      </Badge>
    );
  }
  return (
    <Badge color="success" title={`Signed with key ${entry.signedBy}`} className="w-fit">
      signed
    </Badge>
  );
};

const roles = [
  ['Admins', 'admins'],
  ['Editors', 'editors'],
  ['Viewers', 'viewers'],
] as const;

/** A config's access settings, folded away: its grants by role, its providers, and its keys' fingerprints. */
const SettingsDetails = ({ settings }: { settings: AccessSettings }) => {
  const rows: [string, string[]][] = [
    ...roles.map(([label, role]): [string, string[]] => [label, (settings.access[role] ?? []).map(describeGrant)]),
    ['Sign-in providers', (settings.providers ?? []).map(describeProvider)],
    ['Admin keys', settings.adminKeys ?? []],
    ['Signing key', [settings.signingKey]],
    ['Fallback signing keys', settings.fallbackSigningKeys ?? []],
  ];
  return (
    <details className="text-xs">
      <summary className="cursor-pointer text-gray-600 dark:text-gray-400">Access settings</summary>
      <dl className="mt-1 grid grid-cols-[auto_1fr] gap-x-3 gap-y-1">
        {rows
          .filter(([, values]) => values.length > 0)
          .map(([label, values]) => (
            <div key={label} className="contents">
              <dt className="font-medium text-gray-700 dark:text-gray-300">{label}</dt>
              <dd>
                <ul>
                  {values.map((value) => (
                    <li key={value} className="break-words">
                      {value}
                    </li>
                  ))}
                </ul>
              </dd>
            </div>
          ))}
      </dl>
    </details>
  );
};
