// The wire types realm's API shares with the TypeScript SDK are the SDK's
// (sdk/typescript/src/types.ts), so the two cannot drift; only the shapes the
// UI alone reads are declared here, and response.test.ts holds each to its
// schema in sdk/schema/openapi.json. Type-only, so nothing of the SDK reaches the
// bundle.
export type {
  Clause,
  Flag,
  FlagType,
  Lifecycle,
  Operator,
  Rollout,
  Schedule,
  Schema,
  TargetingRule,
} from '../../../../sdk/typescript/src/types.ts';
import type { Chamber as WireChamber, Flag } from '../../../../sdk/typescript/src/types.ts';

/** A chamber as the server sends it, whose flags may be null (see withoutNullFlags in utils/flags). */
export type { WireChamber };

/** A flag's value: any JSON, as a custom flag may hold arrays and null. */
export type FlagValue = Flag['value'];

/** Every flag a chamber defines, by key. */
export type Rules = Record<string, Flag>;

/**
 * A chamber as the UI holds it: the server's, without flags written as null, which writes now refuse (api.ts drops
 * them as it loads a chamber, and saving lists each one it removes: see NullFlag in utils/provenance).
 */
export type Chamber = { rules: Rules };

/**
 * How a chamber in a lineage was read: `ok` (its rules hold every flag it
 * defines), `missing` (no chamber at the path; it contributes nothing), or
 * `invalid` (it cannot be parsed; `error` says why).
 */
export type LayerStatus = 'ok' | 'missing' | 'invalid';

/** One chamber that a path's inherited view is built from. */
export type Layer = {
  /** Canonical path, with a trailing slash. */
  path: string;
  status: LayerStatus;
  /** Every flag the chamber defines (`ok` only; omitted when it has none). */
  rules?: Rules;
  /** Why the chamber cannot be parsed (`invalid` only). */
  error?: string;
};

/** The chamber and each parent chamber its inherited view consults, as the server reports them. */
export type Lineage = {
  /** Whether the server applies inheritance at all. */
  inheritable: boolean;
  /** The chamber itself, then each consulted parent, nearest first (missing ones included). */
  layers: Layer[];
  /** Flag key → path of the chamber whose definition is served here; null exactly when `error` is set. */
  sources: Record<string, string> | null;
  /**
   * Flag key → path of the farthest parent that seals it: this chamber cannot define those flags. Omitted when
   * nothing is sealed (and by servers that predate seals).
   */
  sealedBy?: Record<string, string>;
  /**
   * Sealed flag key → paths of the chambers (this one included) whose definitions the seal hides, nearest first.
   * Omitted when there are none.
   */
  hidden?: Record<string, string[]>;
  /** Why the inherited view cannot be built, as clients loading this chamber see it. */
  error?: string;
};

export type Revision = {
  revision: number;
  time: string;
  actor: string;
  /**
   * The user a delegate key said it made the change for: the key's claim, which realm does not verify. Omitted when
   * none was named.
   */
  onBehalfOf?: string;
  operation: 'put' | 'patch' | 'delete';
  etag?: string;
  chamber?: Chamber | null;
};

/** Attribute name → value → human-readable label. */
export type Catalog = Record<string, Record<string, string>>;

export type Role = 'none' | 'viewer' | 'editor' | 'admin';

/** A role a signed-in user holds on the chambers at and beneath a path. */
export type PathRole = {
  /** A chamber path, with a trailing slash. */
  path: string;
  role: Role;
};

export type Principal = {
  kind: 'user' | 'key' | 'adminKey' | 'anonymous';
  id: string;
  name?: string;
  provider?: string;
  /** A signed-in user's role on every chamber (`admin` for admin keys and anonymous callers). */
  role: Role;
  /**
   * The higher roles a signed-in user holds on the chambers at and beneath some paths, sorted by path. Each is higher
   * than `role` and than the roles of the paths above its own. Omitted when there are none.
   */
  paths?: PathRole[];
  /** What a key may do. */
  access?: KeyAccess;
  /** The path a key's access is limited to. */
  path?: string;
  /** Whether a key may label values in the attribute catalog. Omitted when it may not. */
  catalog?: boolean;
  /** Whether a key may name the user it acts for (a delegate key). Omitted when it may not. */
  delegate?: boolean;
  /** Fixed evaluation context attributes on an evaluate key. Omitted when none are set. */
  attributes?: Record<string, string>;
};

export type Provider = {
  name: string;
  displayName: string;
  type: 'oidc' | 'github';
};

/** Who is signed in, and how to sign in when nobody is. */
export type Me = {
  authEnabled: boolean;
  user: Principal | null;
  /**
   * Whether the caller may change every chamber. A signed-in user may also change the chambers beneath their paths
   * with an editor role: use canEditAt (utils/access) for a chamber.
   */
  canEdit: boolean;
  /** Whether the caller may manage API keys and the catalog. */
  isAdmin: boolean;
  providers: Provider[];
  /** Why the access log failed its checks: for administrators only, and absent when it passes them. */
  accessLogProblem?: AccessLogProblem;
};

export type KeyAccess = 'evaluate' | 'read' | 'write';

export type ApiKey = {
  id: string;
  name: string;
  access: KeyAccess;
  path: string;
  /**
   * Whether the key may label values in the attribute catalog, whatever its path (without reading the catalog unless
   * it is scoped to `/`). Omitted when it may not.
   */
  catalog?: boolean;
  createdAt: string;
  createdBy: string;
  /** Whether the key may name the user it acts for. Omitted when it may not. */
  delegate?: boolean;
  /** Fixed evaluation context attributes on an evaluate key. Omitted when none are set. */
  attributes?: Record<string, string>;
};

/** A key to create; its access is limited to path, or `/` when it is empty. */
export type NewKey = {
  name: string;
  access: KeyAccess;
  path?: string;
  /** Lets the key label values in the attribute catalog; `read` and `write` keys only. */
  catalog?: boolean;
  /** Creates a delegate key, which may name the user it acts for: write keys only. */
  delegate?: boolean;
  /** Fixed evaluation context attributes merged over evaluate requests: evaluate keys only. */
  attributes?: Record<string, string>;
};

/** A newly created key; the token is shown only once. */
export type CreatedKey = {
  key: ApiKey;
  token: string;
};

/**
 * Why a server ignores entries of the access log, and refuses access changes: `signature` (an entry is unsigned, or
 * not signed by a key realm knows, or its signature fails), `chain` (an entry is missing, cannot be read, is out of
 * place, or does not follow the one before, or the log does not end at the entry its head names), or `rollback`
 * (storage holds an older log than the server read).
 */
export type AccessLogProblem = {
  reason: 'signature' | 'chain' | 'rollback';
  /**
   * The entry that failed its checks, or the one after the newest when only the log's head did; for a rollback, the
   * newest entry the server had read.
   */
  seq: number;
  message: string;
};

/** What an entry of the access log records; `missing` and `unreadable` stand for an entry the server cannot read. */
export type AccessLogEntryKind =
  | 'keyCreated'
  | 'keyRevoked'
  | 'grantAdded'
  | 'grantRemoved'
  | 'configLoaded'
  | 'checkpoint'
  | 'missing'
  | 'unreadable';

/** Why a checkpoint was written. */
export type CheckpointReason = 'periodic' | 'rotated' | 'repaired';

/** A grant of a role, as the config writes it. */
export type AccessGrant = {
  emails?: string[];
  domains?: string[];
  githubOrgs?: string[];
  groups?: string[];
  paths?: string[];
};

/** A grant stored in the access log, which administrators add and remove. Its paths are absent when it covers every chamber. */
export type StoredGrant = {
  id: string;
  role: 'editor' | 'viewer';
  emails?: string[];
  domains?: string[];
  githubOrgs?: string[];
  groups?: string[];
  paths?: string[];
  createdAt: string;
  createdBy: string;
};

/** A grant an administrator asks realm to store: the role, and whom and where it gives it. */
export type NewGrant = {
  role: 'editor' | 'viewer';
  emails?: string[];
  domains?: string[];
  githubOrgs?: string[];
  groups?: string[];
  paths?: string[];
};

/**
 * A grant that gives roles to signed-in users, as GET /v1/grants lists it: a stored grant, with its id and creation,
 * or one of the config's, which only the config changes.
 */
export type ListedGrant = {
  source: 'stored' | 'config';
  id?: string;
  role: 'admin' | 'editor' | 'viewer';
  emails?: string[];
  domains?: string[];
  githubOrgs?: string[];
  groups?: string[];
  paths?: string[];
  createdAt?: string;
  createdBy?: string;
};

/** A config's grants, by role. */
export type GrantSettings = {
  admins?: AccessGrant[];
  editors?: AccessGrant[];
  viewers?: AccessGrant[];
};

/** A sign-in provider's settings that decide access. */
export type ProviderSettings = {
  name: string;
  type: string;
  issuer?: string;
  hostedDomains?: string[];
  authoritativeDomains?: string[];
  groupsClaim?: string;
};

/** The settings of a config that decide access, as the access log records them; never a secret. */
export type AccessSettings = {
  access: GrantSettings;
  providers?: ProviderSettings[];
  /** The fingerprints of the admin keys whose hashes the config lists (`auth.adminKeyHashes`). */
  adminKeys?: string[];
  /** The fingerprint of the signing key derived from `auth.secret`. */
  signingKey: string;
  /** The fingerprints of the signing keys derived from `auth.fallbackSecrets`. */
  fallbackSigningKeys?: string[];
};

/** What the log says as of a checkpoint. */
export type AccessState = {
  /** The API keys, by id. */
  keys: Record<string, ApiKey>;
  /** The stored grants, by id; absent when there are none. */
  grants?: Record<string, StoredGrant>;
  /** The hash of the access settings of the last config the log recorded. */
  config?: string;
};

/** An entry of the access log; only the fields of its kind are present. */
export type AccessLogEntry = {
  seq: number;
  time: string;
  /** Who made the change, as chamber history names it: `config` for a config loaded, `realm` for realm itself. */
  actor: string;
  kind: AccessLogEntryKind;
  /** The hash of the entry before. */
  prev?: string;
  signedBy?: string;
  /** The key created or revoked. */
  key?: ApiKey;
  /** The grant added or removed. */
  grant?: StoredGrant;
  /** The access settings of the config loaded. */
  config?: AccessSettings;
  reason?: CheckpointReason;
  state?: AccessState;
  /** The entries a checkpoint leaves out, because they failed their checks. */
  discarded?: number[];
  /** Whether the server ignores the entry: it, or one before it, failed its checks. */
  ignored?: boolean;
  /** Whether a fallback key signed the entry, which waits for an admin to confirm it. */
  unconfirmed?: boolean;
};

/** An entry of the log, by number and hash. */
export type LogPosition = {
  seq: number;
  hash: string;
};

/** A page of the access log, newest first. */
export type AccessLogPage = {
  entries: AccessLogEntry[];
  /** The newest entry the server has applied, which monitoring can compare across servers. */
  newest: LogPosition;
  /** The fingerprint of the key the server signs with, derived from `auth.secret`. */
  signingKey: string;
  /** Whether entries a fallback key signed wait for an admin to confirm them (POST /v1/access/checkpoint). */
  awaitingConfirmation?: boolean;
  problem?: AccessLogProblem;
};
