import type { AccessGrant, AccessLogEntry, ProviderSettings } from '../models/response';
import { plural } from './strings';

// The access log in words, for the Access page (components/AccessPage).

/** The Access page's route, below /ui: beneath /_realm/, which no chamber's path can be. */
export const ACCESS_PAGE = '/_realm/access';

/** The entries a repair discarded: "entry 3", "entries 3, 4". */
const entries = (seqs: number[] = []) =>
  seqs.length === 1 ? `entry ${seqs[0]}` : seqs.length === 0 ? 'no entries' : `entries ${seqs.join(', ')}`;

/** What an entry of the access log did, as a sentence without its full stop. */
export const describeEntry = (entry: AccessLogEntry): string => {
  const keys = plural(Object.keys(entry.state?.keys ?? {}).length, 'API key');
  switch (entry.kind) {
    case 'keyCreated':
      return `Created API key “${entry.key?.name ?? ''}”`;
    case 'keyRevoked':
      return `Revoked API key “${entry.key?.name ?? ''}”`;
    case 'grantAdded':
      return `Granted ${entry.grant?.role ?? ''} to ${describeGrant(entry.grant ?? {})}`;
    case 'grantRemoved':
      return `Removed the ${entry.grant?.role ?? ''} grant to ${describeGrant(entry.grant ?? {})}`;
    case 'configLoaded':
      return 'Loaded a config with new access settings';
    case 'missing':
      return 'Missing from storage';
    case 'unreadable':
      return 'Cannot be read';
    case 'checkpoint':
      switch (entry.reason) {
        case 'imported':
          return `Imported ${keys} kept before the access log`;
        case 'adopted':
          return `Adopted ${keys} written before the signing key was set`;
        case 'rotated':
          return 'Signed a checkpoint with a new signing key';
        case 'repaired':
          return `Repaired the log, discarding ${entries(entry.discarded)}`;
        default: {
          const grants = Object.keys(entry.state?.grants ?? {}).length;
          return `Checkpoint of ${keys}${grants > 0 ? ` and ${plural(grants, 'grant')}` : ''}`;
        }
      }
    default:
      // a kind a newer server writes
      return String(entry.kind);
  }
};

/** Whom a grant matches, and where: "sam@example.com, group example:eng, on /prod/". */
export const describeGrant = (grant: AccessGrant): string =>
  [
    ...(grant.emails ?? []),
    ...(grant.domains ?? []).map((d) => `domain ${d}`),
    ...(grant.githubOrgs ?? []).map((o) => `GitHub organization ${o}`),
    ...(grant.groups ?? []).map((g) => `group ${g}`),
    grant.paths?.length ? `on ${grant.paths.join(', ')}` : 'on every chamber',
  ].join(', ');

/** A sign-in provider's settings that decide access: "example (oidc), issuer https://…, groups claim groups". */
export const describeProvider = (p: ProviderSettings): string =>
  [
    `${p.name} (${p.type})`,
    p.issuer && `issuer ${p.issuer}`,
    p.hostedDomains?.length && `hosted domains ${p.hostedDomains.join(', ')}`,
    p.authoritativeDomains?.length && `authoritative domains ${p.authoritativeDomains.join(', ')}`,
    p.groupsClaim && `groups claim ${p.groupsClaim}`,
  ]
    .filter(Boolean)
    .join(', ');
