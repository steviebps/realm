import { Link } from 'react-router-dom';
import { chamberRoute } from '../utils/path';

/** A chamber path or flag key, wrapping anywhere so long ones never overflow. */
export const Name = ({ children }: { children: React.ReactNode }) => (
  <span className="font-medium [overflow-wrap:anywhere]">{children}</span>
);

/** A chamber named in a sentence: "this chamber" when it is the one being viewed, else its path. */
export const ChamberRef = ({ path, here }: { path: string; here: string }) =>
  path === here ? 'this chamber' : <Name>{path}</Name>;

/** A link to the chamber at path, shown as its path. */
export const PathLink = ({ path }: { path: string }) => (
  <Link to={chamberRoute(path)} className="link">
    <Name>{path}</Name>
  </Link>
);
