// The chambers of a subtree, as `GET /v1/chambers/<root>?subtree=true` and
// its event stream serve them (see docs/design/subtree.md).

import { canonicalPath } from './path.js';
import { isRecord, Listeners } from './snapshot.js';
import { NotSubtreeError, parseRevision, RealmError, type Feed } from './transport.js';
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

/**
 * Holds the views of every chamber in a subtree, by path, and notifies
 * listeners when they change. It is the Feed a ServerClient with a path
 * template follows: a read replaces every view; an event stream sends every
 * view, then `synced`, then each change. A view that could not be built (an
 * entry with an `error`, or rules holding a flag the Go SDK would refuse to
 * read) keeps the one held for its path, if any. Data
 * that is not a subtree (from a server that does not support subtree reads,
 * say), or a read without the root's view, is refused and never replaces a
 * view.
 */
export class Subtree implements Feed {
  readonly query = 'subtree=true';
  readonly #root: string;
  #views = new Map<string, View>();
  #loaded = false;
  readonly #listeners = new Listeners();
  // The snapshot an event stream is sending, from its start until its first
  // synced: each path's view, or undefined for one the server could not
  // build.
  #batch: Map<string, View | undefined> | undefined;
  // The paths a stream has sent since its last synced, after its first.
  readonly #seen = new Set<string>();
  // Whether an event since the start of the stream or its last synced could
  // not be read far enough to tell its path: then no path is known to be
  // gone, and synced drops none.
  #unknown = false;

  // Called with each view the subtree starts holding.
  readonly #onView: ((view: View) => void) | undefined;
  // Called after each read with the views it could not build.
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
   * `chambers`). It throws, keeping the views, when data is not a subtree
   * or holds no view of the root, which the server always sends, so that a
   * stray answer never wipes out every view.
   */
  set(data: unknown): void {
    if (!isRecord(data) || !Array.isArray(data.chambers)) throw notSubtree();
    const entries = new Map<string, View | undefined>();
    const unbuilt: Unbuilt[] = [];
    for (const item of data.chambers) {
      const path = entryPath(item);
      if (path === undefined) throw notSubtree('an entry has no "path"');
      const revision = isRecord(item) ? revisionOf(item.revision) : undefined;
      const view = entryView(item, path, revision);
      if (typeof view === 'string') unbuilt.push({ path, error: view });
      entries.set(path, typeof view === 'string' ? undefined : view);
    }
    if (!entries.has(this.#root)) throw notSubtree(`it holds no view of its root ${this.#root}`);
    this.#replace(entries, true);
    this.#onUnbuilt?.(unbuilt);
  }

  /** Starts a new event stream, which first sends the whole subtree. */
  open(): void {
    this.#batch = new Map();
    this.#seen.clear();
    this.#unknown = false;
  }

  /**
   * Receives an event of a subtree stream. It returns true for one that
   * brings the views up to date: `synced`, and each change after the
   * stream's first `synced`. It throws for an event it cannot use, keeping
   * the view held for its path: one that is not JSON or names no path, or
   * a view that could not be built.
   */
  event(name: string, raw: string, revision: number | undefined): boolean {
    switch (name) {
      case 'chamber': {
        const { path, data } = this.#read(raw);
        let view: View | string;
        try {
          view = entryView(data, path, revision);
        } catch (e) {
          // Its path stays as it was.
          this.#sent(path, undefined);
          throw e;
        }
        if (typeof view === 'string') {
          // Its path stays as it was, and the stream reports why, as the Go
          // SDK logs it.
          this.#sent(path, undefined);
          throw new RealmError(`the chamber view of ${path} was not built (${view}); keeping the last one received`);
        }
        this.#sent(path, view);
        if (this.#batch) return false;
        if (view) {
          const held = this.#views.get(path);
          if (!same(held, view)) {
            this.#views.set(path, view);
            this.#onView?.(view);
          }
          // An unchanged view may come at another revision.
          if (held?.raw !== view.raw) this.#listeners.notify();
        }
        return true;
      }
      case 'deleted': {
        const { path } = this.#read(raw);
        if (this.#batch) {
          this.#batch.delete(path);
          return false;
        }
        this.#seen.delete(path);
        if (this.#views.delete(path)) this.#listeners.notify();
        return true;
      }
      case 'synced': {
        // The stream is known to have sent every path only when none went
        // unread and it sent at least the views synced counts (which
        // include those the server could not build); otherwise the paths
        // it did not send are kept. The Go SDK follows the same rule
        // (sdk/conformance/stream.json).
        const counted = syncedCount(raw);
        const sentCount = this.#batch ? this.#batch.size : this.#seen.size;
        const complete = !this.#unknown && (counted === undefined || sentCount >= counted);
        if (this.#batch) {
          const batch = this.#batch;
          this.#batch = undefined;
          this.#replace(batch, complete);
        } else if (complete) {
          // A resync: the whole subtree again, applied as it arrived.
          let dropped = false;
          for (const path of [...this.#views.keys()]) {
            if (!this.#seen.has(path)) dropped = this.#views.delete(path) || dropped;
          }
          if (dropped) this.#listeners.notify();
        }
        this.#seen.clear();
        this.#unknown = false;
        return true;
      }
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
    let data: unknown;
    try {
      data = JSON.parse(raw);
    } catch (e) {
      this.#unknown = true;
      throw e;
    }
    const path = entryPath(data);
    if (path === undefined) {
      this.#unknown = true;
      throw notSubtree('an event has no "path"');
    }
    return { path, data };
  }

  // sent records that the stream sent path, with view (undefined: keep the
  // view held for it).
  #sent(path: string, view: View | undefined): void {
    if (this.#batch) this.#batch.set(path, view);
    else this.#seen.add(path);
  }

  // replace makes entries the views, keeping the view held for a path whose
  // entry is undefined (the server could not build it) and, unless
  // complete, for paths entries leaves out; it notifies listeners of any
  // change, and of the first load.
  #replace(entries: Map<string, View | undefined>, complete: boolean): void {
    const previous = this.#views;
    const next = new Map<string, View>();
    let changed = !this.#loaded;
    for (const [path, entry] of entries) {
      const held = previous.get(path);
      // keep the held view when it is the same, so what is cached on its
      // chamber's objects stays
      const view = entry === undefined || same(held, entry) ? held : entry;
      if (!view) continue;
      next.set(path, view);
      if (view !== held) this.#onView?.(view);
      if (held?.raw !== view.raw) changed = true;
    }
    for (const [path, view] of previous) {
      if (next.has(path)) continue;
      if (complete) changed = true;
      else next.set(path, view);
    }
    this.#views = next;
    this.#loaded = true;
    if (changed) this.#listeners.notify();
  }
}

// same reports whether held is view: the same rules at the same revision.
function same(held: View | undefined, view: View): held is View {
  return held !== undefined && held.raw === view.raw && held.revision === view.revision;
}

// syncedCount returns the views a synced event says the snapshot held (its
// `chambers`), or undefined when it does not say.
function syncedCount(raw: string): number | undefined {
  try {
    const data: unknown = JSON.parse(raw);
    return isRecord(data) && typeof data.chambers === 'number' ? data.chambers : undefined;
  } catch {
    return undefined;
  }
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
