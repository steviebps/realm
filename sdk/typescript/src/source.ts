// What a ServerClient follows and evaluates against: the chamber at one path
// (ChamberSource), or the subtree below a path template's root that the
// template picks a chamber from for each context (SubtreeSource). The client
// chooses one when it is constructed; nothing else in it depends on which. The
// Go SDK has the same seam (pkg/snapshot.go).

import { canonicalPath } from './path.js';
import { isRecord, Snapshot } from './snapshot.js';
import { Subtree, type Unbuilt } from './subtree.js';
import { resolve, type PathTemplate } from './template.js';
import { eventFeed, RealmError, type Feed } from './transport.js';
import type { Chamber, EvaluationContext } from './types.js';
import { checkChamber } from './validate.js';

/** The chamber a context is evaluated against. */
export interface Target {
  /** The chamber's path, such as `/prod/tenants/t-42/`. */
  readonly path: string;
  readonly chamber: Chamber;
  /** The server's revision of the chamber, if it reported one. */
  readonly revision: number | undefined;
}

/** Called with each chamber a Source starts evaluating against, and its path. */
export type OnChamber = (path: string, chamber: Chamber) => void;

/** What a ServerClient follows and evaluates against. */
export interface Source {
  /** The path the client reads and watches: the chamber's, or the template's root. */
  readonly readPath: string;
  /** What the transport delivers the server's data to. */
  readonly feed: Feed;
  /** Whether the server's data has arrived. */
  loaded(): boolean;
  /** Calls listener whenever what the client evaluates against changes. Returns a function that unsubscribes. */
  subscribe(listener: () => void): () => void;
  /**
   * The chamber context is evaluated against, or undefined when there is none
   * yet (or, with a template, context resolves to none). defaults fill in for
   * the attributes context does not set where they pick the chamber.
   */
  pick(context: EvaluationContext, defaults: Record<string, string>): Target | undefined;
}

/** The chamber at one path. */
export class ChamberSource implements Source {
  readonly readPath: string;
  readonly #chamber = new Snapshot<Chamber>({ rules: {} }, asChamber);
  readonly feed: Feed = eventFeed(
    'chamber',
    (data, revision) => this.#chamber.set(data, revision),
    (raw, revision) => this.#chamber.setRaw(raw, revision),
  );

  // The target pick last returned, reused while the chamber is unchanged.
  #target: Target | undefined;

  /**
   * path is the chamber's, as given to the client; it is made canonical.
   * onChamber is called with each chamber received.
   */
  constructor(path: string | undefined, onChamber?: OnChamber) {
    this.readPath = canonicalPath(path ?? '/');
    if (onChamber) this.#chamber.subscribe(() => onChamber(this.readPath, this.#chamber.value));
  }

  loaded(): boolean {
    return this.#chamber.raw !== '';
  }

  subscribe(listener: () => void): () => void {
    return this.#chamber.subscribe(listener);
  }

  pick(): Target | undefined {
    if (!this.loaded()) return undefined;
    const { value: chamber, revision } = this.#chamber;
    const held = this.#target;
    if (held?.chamber === chamber && held.revision === revision) return held;
    return (this.#target = { path: this.readPath, chamber, revision });
  }
}

/** The subtree below a path template's root, which the template picks a chamber from for each context. */
export class SubtreeSource implements Source {
  readonly readPath: string;
  readonly #template: PathTemplate;
  readonly #subtree: Subtree;
  readonly feed: Feed;

  /**
   * onChamber is called with each view of the subtree received, and
   * onUnbuilt after each read with the views it could not build (see
   * Subtree).
   */
  constructor(template: PathTemplate, onChamber?: OnChamber, onUnbuilt?: (unbuilt: Unbuilt[]) => void) {
    this.#template = template;
    this.readPath = template.root;
    this.feed = this.#subtree = new Subtree(
      template.root,
      onChamber && ((v) => onChamber(v.path, v.chamber)),
      onUnbuilt,
    );
  }

  loaded(): boolean {
    return this.#subtree.loaded;
  }

  subscribe(listener: () => void): () => void {
    return this.#subtree.subscribe(listener);
  }

  pick(context: EvaluationContext, defaults: Record<string, string>): Target | undefined {
    const subtree = this.#subtree;
    // a View is a Target
    return resolve(this.#template, (p) => subtree.get(p), context, defaults)?.view;
  }
}

// asChamber returns data as a chamber, or throws when it is not one (a
// gateway or maintenance page in front of the server may answer with other
// JSON), or holds a flag the Go SDK would refuse to read (see checkChamber):
// either way, the last chamber is kept.
function asChamber(data: unknown): Chamber {
  if (!isRecord(data) || !isRecord(data.rules)) throw new RealmError('the server did not return a chamber');
  return checkChamber(data as unknown as Chamber);
}
