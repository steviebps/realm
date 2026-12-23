import { useState } from 'react';
import { Alert } from 'flowbite-react';
import { useQueries } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { ForbiddenError, UnauthorizedError, listChambers } from '../api';
import { ancestorsOf, chamberRoute, nameOf } from '../utils/path';
import { trimSuffix } from '../utils/strings';

/** How many chambers of a level are listed until the user asks for the rest: a chamber may hold thousands. */
const LISTED = 30;

type Props = {
  /** The path of the chamber the tree is opened to, with a trailing slash. */
  path: string;
  /** Whether the page is that chamber's, so its link is marked as the current page. */
  current?: boolean;
  /** Ends the list of the chambers beneath path, as a control that creates one does. */
  children?: React.ReactNode;
};

/** The chambers around the one at path: each of its parents, with the chambers beside them, and the ones beneath it. */
export const ChamberTree = ({ path, current = true, children }: Props) => {
  const chain = [...ancestorsOf(path).reverse(), path];
  const lists = useQueries({
    queries: chain.map((parent) => ({ queryKey: ['list', parent], queryFn: () => listChambers(parent) })),
  });
  // Parents the user may not read are shown without the chambers beside them, and a session that ended leads to sign
  // in; any other failure would otherwise read as a chamber with nothing beneath it.
  const failures = lists.flatMap(({ error }, i) =>
    error && !(error instanceof ForbiddenError) && !(error instanceof UnauthorizedError)
      ? [{ parent: chain[i], message: error.message }]
      : []
  );
  const names = lists.map(({ data = [] }) => data.filter((c) => c !== '.').map((c) => trimSuffix(c, '/')));

  const branch = (depth: number): React.ReactNode => {
    const at = chain[depth];
    const below = depth + 1 < chain.length ? nameOf(chain[depth + 1]) : undefined;
    return (
      <>
        <ChamberLink path={at} current={current && at === path} />
        <Level
          key={at}
          parent={at}
          names={names[depth]}
          open={below}
          branch={below === undefined ? null : branch(depth + 1)}
        >
          {at === path && children}
        </Level>
      </>
    );
  };

  return (
    <nav aria-label="Chambers" className="flex flex-col gap-3">
      <ul>
        <li>{branch(0)}</li>
      </ul>
      {failures.map(({ parent, message }) => (
        <Alert key={parent} color="failure">
          Could not list the chambers below {parent}: {message}
        </Alert>
      ))}
    </nav>
  );
};

const ChamberLink = ({ path, current = false }: { path: string; current?: boolean }) => (
  <Link
    to={chamberRoute(path)}
    aria-current={current ? 'page' : undefined}
    className="nav-item block [overflow-wrap:anywhere]"
  >
    {nameOf(path)}
  </Link>
);

/** The chambers directly beneath parent, one of them (open) with its own branch. */
const Level = ({
  parent,
  names,
  open,
  branch,
  children,
}: {
  parent: string;
  names: string[];
  open?: string;
  branch: React.ReactNode;
  children?: React.ReactNode;
}) => {
  const [all, setAll] = useState(false);
  // the open chamber is on the way to the one shown, so it is listed even when the server doesn't list it
  const listed = open === undefined || names.includes(open) ? names : [...names, open].sort();
  const shown = all ? listed : listed.filter((name, i) => i < LISTED || name === open);
  const more = listed.length - shown.length;
  if (listed.length === 0 && !children) return null;
  return (
    <ul className="ml-3.5 border-l border-line pl-1.5">
      {shown.map((name) => (
        <li key={name}>{name === open ? branch : <ChamberLink path={`${parent}${name}/`} />}</li>
      ))}
      {more > 0 && (
        <li>
          <button type="button" className="nav-item text-slate" onClick={() => setAll(true)}>
            Show {more.toLocaleString()} more
          </button>
        </li>
      )}
      {children && <li>{children}</li>}
    </ul>
  );
};
