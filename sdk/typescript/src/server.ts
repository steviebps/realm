import {
  attributeValue,
  copyValue,
  evaluateChamber,
  hasType,
  nextScheduleChange,
  normalizeContext,
  ruleValue,
  servingRule,
  stringAttributes,
  unsupportedFlags,
  VERSION_ATTRIBUTE,
} from './evaluate.js';
import { Evaluations, type Meter } from './metrics.js';
import { Spans, type Trace } from './spans.js';
import { ChamberSource, SubtreeSource, type Source, type Target } from './source.js';
import type { Unbuilt } from './subtree.js';
import { parseTemplate } from './template.js';
import { pollingInterval, RealmError, Reported, Transport, type ClientOptions, type Following } from './transport.js';
import type { Chamber, EvaluatedFlags, EvaluationContext, FlagType, InitialState } from './types.js';

/** Options for a ServerClient. */
export interface ServerClientOptions extends ClientOptions {
  /**
   * The chamber to read, for example `/prod/checkout/`, or `/` for the root.
   * It is required unless pathTemplate is given: the constructor throws a
   * TypeError without either, or for an empty one.
   */
  path?: string;
  /** Process-wide attributes, such as `environment`, used when a context does not set them. */
  attributes?: Record<string, string>;
  /** This application's version, exposed as the `version` attribute. */
  version?: string;
  /**
   * Instead of `path`: a template, such as
   * `/prod/tenants/{tenantId}/{locationId}/`, that picks the chamber for each
   * context. The client reads (and watches) every chamber below the
   * template's root, its literal prefix (here `/prod/tenants/`), and each
   * getter fills the placeholders with the context's attributes, read as
   * targeting clauses read them (so `{key}` is the context's key, and
   * process-wide attributes fill in for missing ones). It evaluates against
   * the deepest of those paths that has a chamber: a location with no
   * chamber gets its tenant's, and a tenant with none gets the root's.
   * Resolution stops at a value that is missing or empty, contains `/` or
   * `..`, or is `.`. See chamberPath.
   *
   * A placeholder is a whole segment, `{name}`, where name is one or more of
   * `A-Z a-z 0-9 _ - .`; other segments are literal text without braces. The
   * constructor throws a TypeError for an invalid template, or one given
   * with `path`.
   */
  pathTemplate?: string;
  /**
   * An OpenTelemetry meter, such as `metrics.getMeter('my-service')` from
   * `@opentelemetry/api`, to report the values the client serves on, as the
   * observable counter `realm.flag.evaluations`: one count for each value a
   * getter returns (not its fallback), with the attributes `flag` and
   * `rule`, the targeting rule that served it: its id, its position (`#2`)
   * when it has none, or `default`. It carries no chamber path, so a
   * pathTemplate adds no series; see chamberPath to record it yourself.
   * allFlags and initialState count nothing: a page's values are counted
   * where its browser is served them. Without a meter, nothing is counted.
   */
  meter?: Meter;
  /**
   * OpenTelemetry's trace API, `trace` from `@opentelemetry/api`, to set the
   * values the client serves on the active span, when it records: for each
   * value a getter returns (not its fallback), `realm.rule.<flag>`, the rule
   * that served it, named as realm.flag.evaluations names it, and for a
   * boolean or number flag, `realm.flag.<flag>`, the value. `<flag>` is the
   * flag's key with every character outside `A-Z a-z 0-9 _` replaced by
   * `_`. A flag read again in the same span holds the value served last.
   * allFlags and initialState set nothing, and nothing from the context is
   * set. Without it, nothing is set.
   */
  trace?: Trace;
}

const defaultPollingInterval = 15 * 60_000;

/**
 * Why a read returned the caller's fallback: there is no chamber for the
 * context (none has loaded, say), the chamber has no such flag, or the flag
 * is of another type, or of one this version of the SDK does not know.
 */
export type FallbackReason = 'notLoaded' | 'notFound' | 'wrongType';

/** What a read returned: the flag's value, or the caller's fallback and why. */
export interface Reading<T> {
  readonly value: T;
  /** Why value is the caller's fallback, or undefined when it is the flag's. */
  readonly fallback?: FallbackReason;
}

/**
 * A ServerClient's reads for one context, against the chamber pin picked for
 * it. Its getters are the client's, without the context.
 */
export interface PinnedClient {
  /** The value of a boolean flag, or fallback. */
  bool(flag: string, fallback: boolean): boolean;
  /** The value of a string flag, or fallback. */
  string(flag: string, fallback: string): string;
  /** The value of a number flag, or fallback. */
  number(flag: string, fallback: number): number;
  /** The value of a custom (JSON) flag, or fallback; a copy, as the client's json returns it. */
  json<T>(flag: string, fallback: T): T;
  /** The value of a flag, or fallback and why (see ServerClient.read). */
  read(type: 'boolean', flag: string, fallback: boolean): Reading<boolean>;
  read(type: 'string', flag: string, fallback: string): Reading<string>;
  read(type: 'number', flag: string, fallback: number): Reading<number>;
  read<T>(type: 'custom', flag: string, fallback: T): Reading<T>;
  /** Every flag's value, as the client's allFlags returns them. */
  allFlags(): EvaluatedFlags;
  /** The server's revision of the pinned chamber (see ServerClient.revision). */
  revision(): number | undefined;
  /** The path of the pinned chamber (see ServerClient.chamberPath). */
  chamberPath(): string | undefined;
  /**
   * The first time after pin was called at which a schedule in the pinned
   * chamber starts or ends, or undefined when none does, so that an
   * application can cache what it builds from these reads until then. It is
   * in the past when that time came since pin was called.
   *
   * It counts every flag of the chamber, also those whose rules do not match
   * the context, so values may be the same after it. They may also change
   * before it, when someone changes a flag. When pin found no chamber (before
   * the first load, say), it is when pin was called: these reads may have
   * returned fallbacks, which are not worth keeping.
   */
  validUntil(): Date | undefined;
}

/**
 * Reads a chamber with a `read` key and evaluates flags locally, like the Go
 * SDK. Use it in backend services; browsers should use BrowserClient, which
 * never sees the rules. With the pathTemplate option, it reads every chamber
 * below a path and picks one for each context.
 */
export class ServerClient {
  readonly #transport: Transport;
  readonly #options: ServerClientOptions;
  readonly #defaults: Record<string, string>;
  // What the client follows: one chamber at a path, or with a template, the
  // subtree below its root. Nothing else depends on which (see Source).
  readonly #source: Source;
  readonly #evaluations: Evaluations | undefined;
  readonly #spans: Spans | undefined;
  // The background refresh, while started.
  #running: { controller: AbortController; following: Following } | undefined;
  // The flags reported as unsupported (see #noteUnsupported), once each.
  readonly #unsupported = new Set<string>();
  // The views of the subtree the last read could not build (see
  // #noteUnbuilt); undefined when it built every one.
  #unbuilt: Reported | undefined;

  constructor(options: ServerClientOptions) {
    this.#options = options;
    const note = (path: string, chamber: Chamber) => this.#noteUnsupported(path, chamber);
    if (options.pathTemplate !== undefined) {
      if (options.path !== undefined) throw new TypeError('the path and pathTemplate options cannot be combined');
      this.#source = new SubtreeSource(parseTemplate(options.pathTemplate), note, (unbuilt) =>
        this.#noteUnbuilt(unbuilt),
      );
    } else {
      if (!options.path) throw new TypeError('the path option (or pathTemplate) is required; "/" is the root chamber');
      this.#source = new ChamberSource(options.path, note);
    }
    this.#transport = new Transport({ ...options, path: this.#source.readPath });
    // as strings, as contexts are read
    this.#defaults = { ...stringAttributes(options.attributes) };
    const version = attributeValue(options.version);
    if (version) this.#defaults[VERSION_ATTRIBUTE] = version;
    if (options.meter) this.#evaluations = new Evaluations(options.meter);
    if (options.trace) this.#spans = new Spans(options.trace);
  }

  /**
   * Loads the chamber (with pathTemplate, the subtree), then keeps it
   * current in the background. It rejects when the first load fails (for
   * example, a bad key or a missing chamber), but keeps retrying with
   * backoff until stop. A stop before that load has ended makes it reject
   * too, since nothing was loaded. Calling it again while started reflects
   * the current state: it waits for the first load while that is in flight;
   * after that, it resolves once any load has succeeded, and otherwise
   * rejects with the latest failure.
   */
  async start(): Promise<void> {
    const running = this.#running;
    const { controller, following } = running ?? this.#follow();
    try {
      await (running ? following.current() : following.started);
    } catch (e) {
      if (!controller.signal.aborted) throw e;
    }
    if (!following.loaded()) throw new RealmError('the client was stopped before its first load ended');
  }

  // follow starts the background refresh.
  #follow(): { controller: AbortController; following: Following } {
    const controller = new AbortController();
    const following = this.#transport.follow(
      'chambers',
      { method: 'GET' },
      this.#source.feed,
      this.#options.streaming ?? true,
      pollingInterval(this.#options.pollingInterval, defaultPollingInterval),
      controller.signal,
    );
    return (this.#running = { controller, following });
  }

  /** Stops refreshing. The last known values stay available. */
  stop(): void {
    this.#running?.controller.abort();
    this.#running = undefined;
  }

  /**
   * Whether the client has a chamber (with pathTemplate, a subtree) from
   * the server; until it does, getters return their fallbacks. It stays
   * true after stop, as the last known values stay in use.
   */
  isReady(): boolean {
    return this.#source.loaded();
  }

  /**
   * The server's storage revision of the chamber the client evaluates, for
   * example to record on spans or logs which configuration a request ran
   * under. It is the highest revision among the chamber and the parents it
   * inherits from, so it changes whenever any of them does. It is undefined
   * until a chamber arrives, and when the server does not report revisions
   * (only servers on transactional storage, such as postgres, etcd, or
   * boltdb, do). Revisions name a version of the chamber rather than order
   * versions: deleting a parent chamber can lower it.
   *
   * With pathTemplate, it is the revision of the chamber context resolves
   * to (see chamberPath), and undefined when it resolves to none; without,
   * context is ignored.
   *
   * A chamber that changes during a request changes the revision too; read
   * it alongside the flags it describes.
   */
  revision(context?: EvaluationContext): number | undefined {
    return this.#target(context)?.revision;
  }

  /**
   * The path of the chamber the client evaluates for context, such as
   * `/prod/tenants/t-42/`, or undefined when it has none (before the first
   * load, say). With pathTemplate, it is the deepest path the template
   * resolves to for context that has a chamber, so it shows which chamber a
   * context with a mistyped or missing attribute fell back to; without, it
   * is the path option, once the chamber has arrived.
   */
  chamberPath(context?: EvaluationContext): string | undefined {
    return this.#target(context)?.path;
  }

  /**
   * Calls listener whenever the chamber (with pathTemplate, any chamber of
   * the subtree) changes. Returns a function that unsubscribes.
   */
  subscribe(listener: () => void): () => void {
    return this.#source.subscribe(listener);
  }

  /** The value of a boolean flag for context, or fallback. */
  bool(flag: string, context: EvaluationContext | undefined, fallback: boolean): boolean {
    return this.read('boolean', flag, context, fallback).value;
  }

  /** The value of a string flag for context, or fallback. */
  string(flag: string, context: EvaluationContext | undefined, fallback: string): string {
    return this.read('string', flag, context, fallback).value;
  }

  /** The value of a number flag for context, or fallback. */
  number(flag: string, context: EvaluationContext | undefined, fallback: number): number {
    return this.read('number', flag, context, fallback).value;
  }

  /**
   * The value of a custom (JSON) flag for context, or fallback. The value is
   * a copy: changing it does not change what later reads return.
   */
  json<T>(flag: string, context: EvaluationContext | undefined, fallback: T): T {
    return this.read('custom', flag, context, fallback).value;
  }

  /**
   * The value of a flag of type for context, as its getter returns it (json,
   * for a custom one), or fallback and why. For example:
   *
   * ```ts
   * const { value, fallback } = realm.read('boolean', 'new-checkout', context, false);
   * if (fallback) log.warn(`new-checkout is off: ${fallback}`);
   * ```
   */
  read(type: 'boolean', flag: string, context: EvaluationContext | undefined, fallback: boolean): Reading<boolean>;
  read(type: 'string', flag: string, context: EvaluationContext | undefined, fallback: string): Reading<string>;
  read(type: 'number', flag: string, context: EvaluationContext | undefined, fallback: number): Reading<number>;
  read<T>(type: 'custom', flag: string, context: EvaluationContext | undefined, fallback: T): Reading<T>;
  read<T>(type: FlagType, flag: string, context: EvaluationContext | undefined, fallback: T): Reading<T> {
    return this.#read(this.#target(context), flag, context, type, fallback);
  }

  /**
   * Every flag's value for context, for example to bootstrap a page. Custom
   * values are copies, as json returns them.
   */
  allFlags(context?: EvaluationContext): EvaluatedFlags {
    return this.#all(this.#target(context), context);
  }

  /**
   * Picks the chamber context is evaluated against once, and returns reads
   * for context against it, as the Go SDK's NewContextWithEvaluation pins
   * one to a request: every read agrees, even when the chamber changes
   * meanwhile, and revision and chamberPath describe the values read. With
   * pathTemplate, the template is resolved once rather than on every read.
   * Before the client has a chamber for context, there is none to pin, and
   * each read picks one, as the client's getters do.
   */
  pin(context?: EvaluationContext): PinnedClient {
    const pinned = this.#target(context);
    const pinnedAt = Date.now();
    const target = () => pinned ?? this.#target(context);
    const read = <T>(type: FlagType, flag: string, fallback: T) => this.#read(target(), flag, context, type, fallback);
    return {
      bool: (flag, fallback) => read('boolean', flag, fallback).value,
      string: (flag, fallback) => read('string', flag, fallback).value,
      number: (flag, fallback) => read('number', flag, fallback).value,
      json: (flag, fallback) => read('custom', flag, fallback).value,
      read,
      allFlags: () => this.#all(target(), context),
      revision: () => target()?.revision,
      chamberPath: () => target()?.path,
      validUntil: () => {
        const next = pinned ? nextScheduleChange(pinned.chamber, pinnedAt) : pinnedAt;
        return next === undefined ? undefined : new Date(next);
      },
    };
  }

  /**
   * Every flag's value for context, for a page rendered on the server: pass
   * it to the BrowserClient (its initialState option) that renders the page,
   * and send it with the page to the one that hydrates it, so the first
   * render already has the right values in both places.
   *
   * It evaluates context as the server's evaluation endpoint does, which
   * the BrowserClient then asks for, so the values do not change when its
   * evaluation arrives: the process-wide attributes and version are not
   * applied (set them in the context instead), and number and boolean
   * attributes are sent as strings. The state carries the path of the
   * chamber evaluated (with pathTemplate, resolved the same way), which a
   * BrowserClient without a path option evaluates too.
   *
   * Until the client has a chamber for context (before its first load, or
   * with pathTemplate, when context resolves to none), the state has no
   * flags: a page renders fallbacks, not ready, rather than an empty
   * evaluation presented as the server's.
   */
  initialState(context?: EvaluationContext): InitialState {
    const normalized = normalizeContext(context);
    const state: InitialState = { context: normalized };
    // as the evaluation endpoint does: no process-wide attributes
    const target = this.#source.pick(normalized, {});
    if (!target) return state;
    state.flags = this.#evaluate(target.chamber, normalized, {});
    state.path = target.path;
    if (target.revision !== undefined) state.revision = target.revision;
    return state;
  }

  // evaluate returns every flag's value in chamber for context, with defaults
  // filling in for the attributes it does not set. Custom values are copies.
  // It counts nothing and sets nothing on a span: a page gets these values,
  // and a browser's are counted where they are served (the server's
  // evaluation endpoint).
  #evaluate(chamber: Chamber | undefined, context: EvaluationContext, defaults: Record<string, string>): EvaluatedFlags {
    if (!chamber) return {};
    const flags = evaluateChamber(chamber, context, defaults);
    for (const flag of Object.values(flags)) flag.value = copyValue(flag.value);
    return flags;
  }

  // all returns every flag's value in target for context.
  #all(target: Target | undefined, context: EvaluationContext | undefined): EvaluatedFlags {
    return this.#evaluate(target?.chamber, context ?? {}, this.#defaults);
  }

  // read returns the value of flag in target for context when it has type want
  // (a copy of a custom one), counting it and setting it on the active span,
  // and otherwise fallback. The chambers it reads were checked when they
  // arrived (see checkChamber), so a flag of a type this SDK does not know
  // is the only one it cannot serve.
  #read<T>(
    target: Target | undefined,
    key: string,
    context: EvaluationContext | undefined,
    want: FlagType,
    fallback: T,
  ): Reading<T> {
    if (!target) return { value: fallback, fallback: 'notLoaded' };
    const { rules } = target.chamber;
    const flag = rules && Object.hasOwn(rules, key) ? rules[key] : undefined;
    if (!flag) return { value: fallback, fallback: 'notFound' };
    const rule = servingRule(key, flag, context ?? {}, this.#defaults);
    const value = ruleValue(flag, rule);
    if (!hasType(flag.type, value, want)) return { value: fallback, fallback: 'wrongType' };
    this.#evaluations?.count(key, flag, rule);
    this.#spans?.record(key, flag, rule);
    return { value: copyValue(value) as T };
  }

  // target returns the chamber context is evaluated against, with the
  // process-wide attributes filling in for those it does not set, or
  // undefined when there is none, or context has a shape it cannot read.
  #target(context: EvaluationContext | undefined): Target | undefined {
    try {
      return this.#source.pick(context ?? {}, this.#defaults);
    } catch {
      return undefined;
    }
  }

  // noteUnsupported reports, once each, the flags of chamber (at path) this
  // SDK cannot fully evaluate, as the Go SDK logs them.
  #noteUnsupported(path: string, chamber: Chamber): void {
    const fresh = unsupportedFlags(chamber).filter((key) => !this.#unsupported.has(key));
    if (fresh.length === 0) return;
    for (const key of fresh) this.#unsupported.add(key);
    this.#transport.report(
      new RealmError(
        `these flags in ${path} use flag types or targeting operators this version of the realm SDK does not support: ${fresh.join(', ')}; a flag of an unknown type returns the caller's fallback, and a rule with an unknown operator never matches; upgrade the SDK`,
      ),
    );
  }

  // noteUnbuilt reports the views of the subtree a read could not build,
  // which keep the last ones received for their paths, as the Go SDK logs
  // them; reads that cannot build the same ones are reported again every five
  // minutes.
  #noteUnbuilt(unbuilt: Unbuilt[]): void {
    const key = unbuilt.map((u) => `${u.path}\n${u.error}`).join('\n');
    const [first] = unbuilt;
    if (!first) {
      this.#unbuilt = undefined;
      return;
    }
    if (this.#unbuilt?.key !== key) this.#unbuilt = new Reported(key);
    else if (!this.#unbuilt.again()) return;
    const others = unbuilt.length > 1 ? ` and ${unbuilt.length - 1} more` : '';
    this.#transport.report(
      new RealmError(
        `the chamber view of ${first.path}${others} in the subtree was not built (${first.error}); keeping the last ones received for them`,
      ),
    );
  }
}

// Characters escaped by serializeInitialState: those that could end or
// comment out a script element, and the line separators older JavaScript
// parsers reject in string literals.
const unsafeInScript = /[<>&\u2028\u2029]/g;

/**
 * The JSON text of state, safe to place inside an HTML `<script>` element:
 * `<`, `>`, `&`, U+2028, and U+2029 are written as `\u` escapes, so a
 * context attribute such as `</script>` cannot end the element. It parses
 * back with JSON.parse, or as a JavaScript expression. For example:
 *
 * ```html
 * <script id="realm-state" type="application/json">${serializeInitialState(state)}</script>
 * ```
 */
export function serializeInitialState(state: InitialState): string {
  return JSON.stringify(state).replace(unsafeInScript, (c) => `\\u${c.charCodeAt(0).toString(16).padStart(4, '0')}`);
}
