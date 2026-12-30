// The chambers of a subtree, as `GET /v1/chambers/<root>?subtree=true` and
// its event stream serve them (see docs/design/subtree.md).

import { canonicalPath } from './path.js';
import { isRecord, Listeners } from './snapshot.js';
import { NotSubtreeError, parseRevision, RealmError, ResumeError, type Feed } from './transport.js';
import type { Chamber } from './types.js';
import { checkChamber } from './validate.js';

/** A view of a subtree that could not be built, at path, and why. */
export interface Unbuilt {
  readonly path: string;
  readonly error: string;
}

/** The inherited view of one chamber of a subtree, as the server built it. */
export interface View {
  /** The chamber's canonical path, such as `/prod/tenants/t-42/`. */
  readonly path: string;
  readonly chamber: Chamber;
  /** The server's revision of the view (see parseRevision), if it reported one. */
  readonly revision: number | undefined;
  // The view's rules as JSON text, which tells an unchanged view.
  readonly raw: string;
}

/** What a stream's chamber or deleted event makes of the view held for its path. */
interface Change {
  readonly path: string;
  /** Undefined when it could not be built: the one held stays. */
  readonly view?: View;
  readonly deleted?: boolean;
}

/**
 * Holds the views of every chamber in a subtree, by path, and notifies
 * listeners when they change. It is the Feed a ServerClient with a path
 * template follows: a read replaces every view; an event stream sends every
 * view (or, when it resumes, what changed after the position it was asked to
 * continue from), then `synced`, then each change. A view that could not be
 * built (an entry with an `error`, or rules holding a flag the Go SDK would
 * refuse to read) keeps the one held for its path, if any. Data that is not a
 * subtree (from a server that does not support subtree reads, say), or a read
 * without the root's view, is refused and never replaces a view.
 *
 * The Go SDK follows the same rules (subtreeSync in pkg/subtree.go), which
 * sdk/conformance/stream.json holds both to.
 */
export class Subtree implements Feed {
  readonly query = 'subtree=true';
  readonly #root: string;
  // The view of each path; undefined for one whose view could not be built,
  // and none was held of: its chamber is known of, but serves nothing.
  readonly #views = new Map<string, View | undefined>();
  #position: string | undefined;
  #loaded = false;
  readonly #listeners = new Listeners();

  // What the open stream has sent:

  // Whether it was asked to continue from the position of the views held.
  #continues = false;
  // The changes it sent before its first synced that still count, by path (see
  // stage); undefined after it.
  #staged: Map<string, Change[]> | undefined;
  // The paths it sent since its last synced, built or not.
  #sent = new Set<string>();
  // Whether an event since its last synced could not be read far enough to
  // tell its path: then the stream is not known to have sent every path.
  #unread = false;
  // Whether the views may lack a change it sent or left out. They then have
  // no position until a whole snapshot arrives.
  #lacking = false;

  // Called with each view the subtree starts holding.
  readonly #onView: ((view: View) => void) | undefined;
  readonly #onUnbuilt: ((unbuilt: Unbuilt[]) => void) | undefined;

  /**
   * root is the subtree's path (canonical), which every read must hold a
   * view of; onView is called with each view the subtree starts holding,
   * and onUnbuilt after each read with the views it could not build (none
   * when it built every one).
   */
  constructor(root: string, onView?: (view: View) => void, onUnbuilt?: (unbuilt: Unbuilt[]) => void) {
    this.#root = root;
    this.#onView = onView;
    this.#onUnbuilt = onUnbuilt;
  }

  /** Whether a whole subtree has arrived from the server. */
  get loaded(): boolean {
    return this.#loaded;
  }

  /**
   * The position the views are complete up to, or undefined when that is not
   * known: before the first load, when the server gave none, or when the
   * views may lack a change.
   */
  get since(): string | undefined {
    return this.#position;
  }

  /** The view of the chamber at path (canonical, such as `/prod/`), if one is held. */
  get(path: string): View | undefined {
    return this.#views.get(path);
  }

  /** Calls listener whenever the views change. Returns a function that unsubscribes. */
  subscribe(listener: () => void): () => void {
    return this.#listeners.subscribe(listener);
  }

  /**
   * Replaces every view with those of a subtree read's data (its
   * `chambers`), complete up to position. It throws, keeping the views, when
   * data is not a subtree or holds no view of the root, which the server
   * always sends, so that a stray answer never wipes out every view.
   */
  set(data: unknown, _revision?: number, position?: string): void {
    if (!isRecord(data) || !Array.isArray(data.chambers)) throw notSubtree();
    const paths = new Set<string>();
    const changes: Change[] = [];
    const unbuilt: Unbuilt[] = [];
    for (const item of data.chambers) {
      const path = entryPath(item);
      if (path === undefined) throw notSubtree('an entry has no "path"');
      const revision = isRecord(item) ? revisionOf(item.revision) : undefined;
      const view = entryView(item, path, revision);
      if (typeof view === 'string') unbuilt.push({ path, error: view });
      paths.add(path);
      changes.push({ path, view: typeof view === 'string' ? undefined : view });
    }
    if (!paths.has(this.#root)) throw notSubtree(`it holds no view of its root ${this.#root}`);
    this.#apply(changes, paths);
    this.#position = position;
    this.#onUnbuilt?.(unbuilt);
  }

  /**
   * Starts a new event stream, which was asked to continue from since, the
   * position the views had then, or for every view.
   */
  open(since?: string): void {
    this.#continues = since !== undefined;
    this.#staged = new Map();
    this.#sent = new Set();
    this.#unread = false;
    this.#lacking = false;
  }

  /**
   * Receives an event of a subtree stream. It returns true for one that
   * brings the views up to date: `synced`, and each change after the
   * stream's first `synced`. It throws for an event it cannot use, keeping
   * the view held for its path: one that is not JSON or names no path, or
   * a view that could not be built. It throws a ResumeError for a `synced`
   * that shows the stream did not continue from the views held.
   */
  event(name: string, raw: string, revision: number | undefined): boolean {
    switch (name) {
      case 'chamber': {
        const { path, data } = this.#read(raw);
        let view: View | string;
        try {
          view = entryView(data, path, revision);
        } catch (e) {
          this.#change({ path });
          throw e;
        }
        if (typeof view === 'string') {
          this.#change({ path });
          // the stream reports why, as the Go SDK logs it
          throw new RealmError(`the chamber view of ${path} was not built (${view}); keeping the last one received`);
        }
        return this.#change({ path, view });
      }
      case 'deleted':
        return this.#change({ path: this.#read(raw).path, deleted: true });
      case 'position': {
        const data: unknown = JSON.parse(raw);
        const position = isRecord(data) ? data.position : undefined;
        if (typeof position !== 'string' || position === '') {
          throw new RealmError('the server sent a position event without a "position"');
        }
        if (!this.#staged && !this.#lacking) this.#position = position;
        return false;
      }
      case 'synced':
        this.#synced(raw);
        return true;
      default:
        // newer servers may send other events
        return false;
    }
  }

  // read parses the data of a chamber or deleted event, returning its path.
  // It throws when the data is not JSON or has no path, noting that a path
  // went unread; a NotSubtreeError, for an event without a path, ends the
  // stream: the server does not stream subtrees.
  #read(raw: string): { path: string; data: unknown } {
    try {
      const data: unknown = JSON.parse(raw);
      const path = entryPath(data);
      if (path === undefined) throw notSubtree('an event has no "path"');
      return { path, data };
    } catch (e) {
      this.#unread = true;
      this.#lacking = true;
      // while changes are staged, the views held are as complete as they were
      if (!this.#staged) this.#position = undefined;
      throw e;
    }
  }

  // change records a change the stream sent, and applies it unless it is
  // staged; it reports whether it applied it.
  #change(change: Change): boolean {
    if (change.deleted) this.#sent.delete(change.path);
    else this.#sent.add(change.path);
    if (this.#staged) {
      stage(this.#staged, change);
      return false;
    }
    this.#apply([change]);
    return true;
  }

  // synced applies a synced event, and before it, what is staged. A snapshot
  // drops the paths it did not send, but only when it is known to have sent
  // every one: none went unread, and it sent at least as many as the event
  // counts (which includes views the server could not build). A stream that
  // resumed left out what did not change, so it drops none; when its count is
  // missing, or is not that of the paths held, it may not have continued from
  // the views held. Then synced throws a ResumeError, and leaves them without
  // a position, so that the next stream sends every view.
  #synced(raw: string): void {
    // had an event that cannot be read said that the stream resumed, the
    // stream left paths out
    const { chambers, resumed, position } = readSynced(raw) ?? { resumed: this.#continues && !!this.#staged };
    const sent = this.#sent;
    if (!resumed) this.#lacking = this.#unread || (chambers !== undefined && sent.size < chambers);
    const changes = [...(this.#staged?.values() ?? [])].flat();
    this.#staged = undefined;
    this.#sent = new Set();
    this.#unread = false;
    this.#position = undefined;
    this.#apply(changes, resumed || this.#lacking ? undefined : sent);
    if (resumed && chambers !== this.#views.size) {
      throw new ResumeError(
        `the stream resumed with ${chambers ?? 'an unknown number of'} chambers, and the client knows of ${this.#views.size}; asking for every view again`,
      );
    }
    if (!this.#lacking) this.#position = position;
  }

  // apply applies changes to the views, in order, then drops every path not
  // in only, when it is given. It notifies listeners of any change to what the
  // views serve, and of the first load.
  #apply(changes: readonly Change[], only?: ReadonlySet<string>): void {
    let changed = !this.#loaded;
    const added: View[] = [];
    for (const c of changes) {
      const held = this.#views.get(c.path);
      if (c.deleted) {
        this.#views.delete(c.path);
        if (held) changed = true;
      } else if (!c.view || same(held, c.view)) {
        // keep the held view when it is the same, so what is cached on its
        // chamber's objects stays
        this.#views.set(c.path, held);
      } else {
        this.#views.set(c.path, c.view);
        added.push(c.view);
        // an unchanged view may come at another revision
        if (held?.raw !== c.view.raw) changed = true;
      }
    }
    if (only) {
      for (const [path, view] of this.#views) {
        if (only.has(path)) continue;
        this.#views.delete(path);
        if (view) changed = true;
      }
    }
    this.#loaded = true;
    for (const view of added) this.#onView?.(view);
    if (changed) this.#listeners.notify();
  }
}

// stage stages change in place of the changes of its path it makes irrelevant,
// so that a snapshot the server starts over, which it does as often as reading
// the chambers fails, does not grow what is staged.
function stage(staged: Map<string, Change[]>, change: Change): void {
  const was = staged.get(change.path) ?? [];
  if (change.deleted || change.view) {
    staged.set(change.path, [change]);
  } else if (was.length === 0 || was.at(-1)?.deleted) {
    // The view could not be built, so the one before it stays, unless that was
    // deleted: then the path is known again, without a view.
    staged.set(change.path, [...was, change]);
  }
}

// same reports whether held is view: the same rules at the same revision.
function same(held: View | undefined, view: View): boolean {
  return held !== undefined && held.raw === view.raw && held.revision === view.revision;
}

/** The data of a synced event. */
interface Synced {
  /** Undefined when the event does not count them. */
  readonly chambers?: number;
  readonly resumed: boolean;
  readonly position?: string;
}

// readSynced returns the data of a synced event, or undefined when it cannot
// be read. A field of another type cannot, as in the Go SDK: a `resumed` taken
// for missing would drop every view the stream left out.
function readSynced(raw: string): Synced | undefined {
  let data: unknown;
  try {
    data = JSON.parse(raw);
  } catch {
    return undefined;
  }
  if (!isRecord(data)) return undefined;
  const chambers = data.chambers ?? undefined;
  const resumed = data.resumed ?? false;
  const position = data.position ?? '';
  if (chambers !== undefined && typeof chambers !== 'number') return undefined;
  if (typeof resumed !== 'boolean' || typeof position !== 'string') return undefined;
  return { chambers, resumed, position: position || undefined };
}

function notSubtree(why = 'the response holds no "chambers"'): NotSubtreeError {
  return new NotSubtreeError(
    `not a subtree (${why}); the realm server may predate subtree reads: upgrade it, or use path`,
  );
}

// entryPath returns the canonical path of a subtree entry (an element of a
// read's chambers, or the data of an event), as the Go SDK reads it, or
// undefined when it names none.
function entryPath(entry: unknown): string | undefined {
  if (!isRecord(entry)) return undefined;
  const path = entry.path;
  return typeof path === 'string' && path !== '' ? canonicalPath(path) : undefined;
}

// entryView returns the view in a subtree entry, at path and revision, or
// why it could not be built: the server could not build it (the entry has
// an `error`), or its rules hold a flag the Go SDK would refuse to read (see
// checkChamber), which it does not build either. It throws for an entry
// with neither rules nor an error.
function entryView(entry: unknown, path: string, revision: number | undefined): View | string {
  if (isRecord(entry) && isRecord(entry.rules)) {
    const chamber = { rules: entry.rules } as unknown as Chamber;
    try {
      checkChamber(chamber);
    } catch (e) {
      return `its rules cannot be read: ${(e as Error).message}`;
    }
    return { path, chamber, revision, raw: JSON.stringify(entry.rules) };
  }
  if (isRecord(entry) && typeof entry.error === 'string') return `the server could not build it: ${entry.error}`;
  throw new RealmError(`the server did not return a chamber for ${path}`);
}

// revisionOf reads the revision of a subtree read's entry, as parseRevision
// reads a header.
function revisionOf(value: unknown): number | undefined {
  return typeof value === 'number' || typeof value === 'string' ? parseRevision(String(value)) : undefined;
}
