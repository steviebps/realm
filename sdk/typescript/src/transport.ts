import { canonicalPath } from './path.js';
import { isRecord } from './snapshot.js';
import { readEvents } from './sse.js';

/** Options shared by both clients. */
export interface ClientOptions {
  /** The realm server, for example `https://realm.example.com`. */
  address: string;
  /** An API key, sent as a bearer token. */
  token?: string;
  /** The chamber to read, for example `/prod/checkout/`. Defaults to `/`. */
  path?: string;
  /**
   * Keep values current with a server-sent event stream (the default), or
   * poll. While the stream keeps failing, the client polls as well.
   */
  streaming?: boolean;
  /**
   * How often to poll, in milliseconds, when streaming is off or while the
   * stream keeps failing. Each wait varies by up to a tenth either way, at
   * random.
   */
  pollingInterval?: number;
  /**
   * How long, in milliseconds, to wait for a response (for an event stream,
   * until its headers arrive) before giving up and retrying. Defaults to
   * 10 seconds; 0 waits forever.
   */
  requestTimeout?: number;
  /**
   * Called when a refresh fails, the first load included (start rejects
   * with it too); the last known values stay in use. A failure that repeats
   * the stream's or its fallback polling's previous one is not reported
   * again, whichever hit it, until the main refresh (the stream, or polling
   * when streaming is off) works again. Defaults to console.warn, which also
   * notes that recovery with console.info. A ServerClient also reports here,
   * once each, the flags it cannot serve because they use a flag type or
   * targeting operator this version of the SDK does not know.
   */
  onError?: (error: Error) => void;
  /** The fetch implementation; defaults to the global fetch. */
  fetch?: typeof fetch;
}

/**
 * What a Transport follows on a route, and where the data goes: one event's
 * data (see eventFeed), or a follower of several events, such as a Subtree.
 * Its methods throw when the data is not what the route serves, which the
 * Transport treats as a failed refresh that keeps the last data.
 */
export interface Feed {
  /**
   * The query (without `?`) that requests and event streams carry, such as
   * `subtree=true`; none when empty or undefined.
   */
  readonly query?: string;
  /**
   * Receives already-parsed data, from a request, with the server's revision
   * of it (see parseRevision), if the server reported one.
   */
  set(data: unknown, revision: number | undefined): void;
  /** Called when an event stream opens, before its first event. */
  open?(): void;
  /**
   * Receives an event of a stream: its name, its data (JSON text), and its
   * revision (see parseRevision). It returns whether the event brought the
   * data up to date, which counts as a successful refresh; an event it
   * ignores (one of another name, or part of a snapshot still arriving)
   * returns false.
   */
  event(name: string, raw: string, revision: number | undefined): boolean;
}

/**
 * Returns a Feed that passes a request's data to set, and the JSON text of
 * the events named event to setRaw, ignoring other events. Both throw when
 * the data is not what the route serves.
 */
export function eventFeed(
  event: string,
  set: (data: unknown, revision: number | undefined) => void,
  setRaw: (raw: string, revision: number | undefined) => void,
): Feed {
  return {
    set,
    event(name, raw, revision) {
      if (name !== event) return false;
      setRaw(raw, revision);
      return true;
    },
  };
}

/** The response header carrying the server's storage revision of a read. */
const revisionHeader = 'X-Realm-Revision';

/**
 * Parses a revision the server sent (its revision header, or an event's id):
 * a positive integer, or undefined when there is none or it is not one.
 * Revisions JavaScript cannot represent exactly are treated as missing.
 */
export function parseRevision(value: string | null | undefined): number | undefined {
  if (!value || !/^\d+$/.test(value.trim())) return undefined;
  const revision = Number(value.trim());
  return Number.isSafeInteger(revision) && revision > 0 ? revision : undefined;
}

/** A route a Transport keeps current; see Transport.follow. */
export interface Following {
  /** Settles when the first load does, rejecting if it failed. */
  readonly started: Promise<void>;
  /**
   * Settles with the current state: as started does until the first load
   * settles; after that, resolved once any data has reached the sink, and
   * otherwise rejected with the latest failure.
   */
  current(): Promise<void>;
}

/** An error from the realm server, with its HTTP status. */
export class RealmError extends Error {
  readonly status: number | undefined;
  /**
   * How long, in milliseconds, the server asked clients to wait before
   * retrying (the Retry-After header of a 429 or 503 response), if it did.
   */
  readonly retryAfter: number | undefined;

  constructor(message: string, status?: number, retryAfter?: number) {
    super(message);
    this.name = 'RealmError';
    this.status = status;
    this.retryAfter = retryAfter;
  }
}

/**
 * An answer to a subtree read or watch that is not a subtree: the server
 * likely predates subtree reads. It is retried after minutes, as a refused
 * key is.
 */
export class NotSubtreeError extends RealmError {}

// The constants below match the Go SDK's (pkg/refresh.go, pkg/realm.go).

// The backoff after a transient failure: from a second, doubling up to 30.
const initialBackoff = 1_000;
const maxBackoff = 30_000;
// The backoff after a refusal (401 or 403: a bad or revoked key), a 404 (no
// such chamber), or a server that does not serve subtrees, which retrying
// soon would not fix: from a minute, doubling up to five.
const initialSlowBackoff = 60_000;
const maxSlowBackoff = 5 * 60_000;
// The longest wait a Retry-After header can ask for.
const maxRetryAfter = 5 * 60_000;
// The server sends a heartbeat every 30 seconds.
const idleTimeout = 75_000;
const defaultRequestTimeout = 10_000;
// A stream that goes this many attempts in a row, or this long, without
// delivering an event is helped by polling until it delivers one again.
const fallbackAttempts = 3;
const fallbackDelay = 60_000;
// How often to try the stream again after the server answered a watch with
// the data itself (it does not stream).
const streamRetryAfterFallback = 5 * 60_000;

// The state the refresh loops of one follow share.
interface FollowState {
  // Whether the first load has settled.
  settled: boolean;
  // Whether data has reached the sink, and when it last did.
  loaded: boolean;
  refreshed: number;
  // Why the latest refresh failed, unless one has succeeded since.
  failure: Error | undefined;
}

// The loops of a follow that refresh it: its requests (the first load, and
// polling) and its event stream.
type Loop = 'requests' | 'stream';

// A follow's record of how its refreshes went; see Transport.#monitor.
interface Monitor {
  // A refresh by loop failed.
  failed(error: Error, loop: Loop): void;
  // The main refresh (the stream, or polling when it is the only one)
  // brought the data up to date: refreshing works again.
  succeeded(): void;
  // The fallback polling of a failing stream brought the data up to date:
  // the data is current, but the stream still fails, so its failures stay
  // reported.
  refreshed(): void;
}

/** Talks to one chamber of a realm server, or to the subtree below it. */
export class Transport {
  readonly #onError: (error: Error) => void;
  // Notes that refreshing works again after a reported failure.
  readonly #onRecover: () => void;
  readonly #fetch: typeof fetch;
  readonly #base: URL;
  readonly #path: string;
  readonly #token: string | undefined;
  readonly #timeout: number;

  constructor(options: ClientOptions) {
    this.#base = new URL(options.address);
    this.#token = options.token;
    this.#timeout = options.requestTimeout ?? defaultRequestTimeout;
    this.#fetch = options.fetch ?? globalThis.fetch.bind(globalThis);
    if (options.onError) {
      this.#onError = options.onError;
      this.#onRecover = () => {};
    } else {
      this.#onError = (e) => console.warn('[realm]', e.message);
      this.#onRecover = () => console.info('[realm] recovered: refreshing works again');
    }
    // canonical, with each segment escaped: "/prod/x%3Fy/"
    this.#path = canonicalPath(options.path ?? '/')
      .split('/')
      .map(encodeURIComponent)
      .join('/');
  }

  /** The URL of route for this chamber, with an optional query such as `?watch=true`. */
  url(route: 'chambers' | 'evaluate', query = ''): string {
    return new URL(`/v1/${route}${this.#path}${query}`, this.#base).toString();
  }

  #init(init: RequestInit, accept: string, signal?: AbortSignal): RequestInit {
    const headers = new Headers(init.headers);
    headers.set('Accept', accept);
    if (this.#token) headers.set('Authorization', `Bearer ${this.#token}`);
    if (init.body !== undefined) headers.set('Content-Type', 'application/json');
    return { ...init, headers, signal };
  }

  /**
   * Reports error to onError. An onError that throws is reported to
   * console.error; it never reaches the caller, which may be a background
   * refresh that must carry on.
   */
  report(error: Error): void {
    try {
      this.#onError(error);
    } catch (e) {
      console.error('[realm] onError threw', e);
    }
  }

  // monitor returns a follow's monitor, which records in state how its
  // refreshes went; the stream and its fallback polling share it. It reports
  // a failure to onError unless it repeats the previous failure of either
  // loop (the same status and message), so that a refused key or an outage
  // is reported once rather than on every retry, by every loop, and two
  // loops that fail in different ways (a sign-in page in front of the
  // server is neither JSON nor an event stream) do not take turns reporting
  // theirs; once the main refresh works again, that is noted, and failures
  // are reported again after it.
  #monitor(state: FollowState): Monitor {
    // Each loop's latest failure, until the main refresh works again.
    const last: Record<Loop, string | undefined> = { requests: undefined, stream: undefined };
    const current = () => {
      state.loaded = true;
      state.refreshed = Date.now();
      state.failure = undefined;
    };
    return {
      failed: (error, loop) => {
        state.failure = error;
        const key = `${error.name} ${error instanceof RealmError ? error.status : ''} ${error.message}`;
        const repeated = key === last.requests || key === last.stream;
        last[loop] = key;
        if (!repeated) this.report(error);
      },
      refreshed: current,
      succeeded: () => {
        current();
        if (last.requests === undefined && last.stream === undefined) return;
        last.requests = last.stream = undefined;
        try {
          this.#onRecover();
        } catch {
          // console.info, replaced by something that throws: not worth stopping for
        }
      },
    };
  }

  /**
   * Performs a request, with an optional query (without `?`), and returns
   * the data in the response envelope (or undefined when there is none) and
   * the server's revision of it (see parseRevision). It rejects when no
   * complete response
   * arrives within the request timeout.
   */
  async request(
    route: 'chambers' | 'evaluate',
    init: RequestInit,
    signal?: AbortSignal,
    query = '',
  ): Promise<{ data: unknown; revision: number | undefined }> {
    const d = deadline(this.#timeout, signal);
    try {
      const res = await this.#fetch(
        this.url(route, query ? `?${query}` : ''),
        this.#init(init, 'application/json', d.signal),
      );
      const body: unknown = await res.json().catch(() => undefined);
      if (d.expired()) throw d.error();
      if (!res.ok) throw await errorFrom(res, body);
      // For example, a captive portal's login page.
      if (body === undefined) throw new RealmError('the server did not return JSON', res.status);
      return { data: isRecord(body) ? body.data : undefined, revision: parseRevision(res.headers.get(revisionHeader)) };
    } catch (e) {
      throw d.expired() ? d.error() : e;
    } finally {
      d.dispose();
    }
  }

  /**
   * Loads route into feed, then keeps it current until signal aborts: over
   * an event stream when streaming (polling every interval milliseconds as
   * well while the stream keeps failing), otherwise by polling. Its started
   * rejects when the first load fails, but refreshing carries on in the
   * background (an event stream starts with the full data), so the feed
   * fills once the server is reachable.
   */
  follow(
    route: 'chambers' | 'evaluate',
    init: RequestInit,
    feed: Feed,
    streaming: boolean,
    interval: number,
    signal: AbortSignal,
  ): Following {
    const state: FollowState = { settled: false, loaded: false, refreshed: 0, failure: undefined };
    const started = this.#follow(route, init, feed, streaming, interval, signal, state);
    return {
      started,
      current: () => {
        if (!state.settled) return started;
        return state.loaded ? Promise.resolve() : Promise.reject(state.failure);
      },
    };
  }

  async #follow(
    route: 'chambers' | 'evaluate',
    init: RequestInit,
    feed: Feed,
    streaming: boolean,
    interval: number,
    signal: AbortSignal,
    state: FollowState,
  ): Promise<void> {
    // load requests the data and delivers it, unless its signal aborted first.
    const load = async (signal: AbortSignal) => {
      const { data, revision } = await this.request(route, init, signal, feed.query);
      if (!signal.aborted) feed.set(data, revision);
    };
    // one monitor for the follow: the stream and its fallback polling report
    // through it, so an outage is reported once
    const monitor = this.#monitor(state);
    let failure: Error | undefined;
    try {
      await load(signal);
      state.loaded = true;
      state.refreshed = Date.now();
    } catch (e) {
      failure = asError(e);
      // reported as any refresh's failure is (started rejects with it too),
      // so that the recovery is noted once a refresh works
      if (!signal.aborted) monitor.failed(failure, 'requests');
    }
    state.settled = true;
    if (signal.aborted) return;
    const background = streaming
      ? this.#watch(route, init, feed, signal, monitor, failure, (polling) =>
          this.#poll(load, interval, polling, state, monitor, undefined, false),
        )
      : this.#poll(load, interval, signal, state, monitor, failure, true);
    // The loops report their own failures; this only keeps a bug in them
    // from becoming an unhandled rejection.
    background.catch((e: unknown) => this.report(asError(e)));
    if (failure) throw failure;
  }

  // watch keeps an event stream open until signal aborts, passing each event
  // to feed; one that brings feed up to date counts as applied, ending the
  // stream's failing. It reconnects with capped exponential
  // backoff and jitter, waiting at least as long as a 503's Retry-After asks;
  // after failure (why the first load failed), it backs off before the first
  // attempt too. In a browser, coming back online cuts a backoff short. An
  // event that cannot be used is reported, leaving the stream open, unless it
  // shows the server does not stream subtrees (a NotSubtreeError), which ends
  // the stream. While the stream goes three attempts in a row, or a minute
  // (a stream open all the while included), without delivering an event, it
  // runs poll as well, until one arrives. A server
  // that answers a watch with the data itself does not stream: the data is
  // applied, and it polls, trying the stream again every few minutes.
  async #watch(
    route: 'chambers' | 'evaluate',
    init: RequestInit,
    feed: Feed,
    signal: AbortSignal,
    monitor: Monitor,
    failure: Error | undefined,
    poll: (signal: AbortSignal) => Promise<void>,
  ): Promise<void> {
    const backoff = new Backoff();
    // The fallback polling, while it runs, and the timer that starts it
    // once the stream has delivered nothing for fallbackDelay.
    let polling: AbortController | undefined;
    let down: ReturnType<typeof setTimeout> | undefined;
    const stopPolling = () => {
      clearTimeout(down);
      polling?.abort();
      polling = undefined;
    };
    signal.addEventListener('abort', stopPolling, { once: true });
    // How many attempts in a row have applied no event, and since when.
    let failures = 0;
    let failingSince = Date.now();
    const startPolling = () => {
      clearTimeout(down);
      if (polling) return;
      polling = new AbortController();
      poll(polling.signal).catch((e: unknown) => this.report(asError(e)));
    };
    const pollWhenDown = () => {
      clearTimeout(down);
      down = setTimeout(startPolling, failingSince + fallbackDelay - Date.now());
    };
    pollWhenDown();
    if (failure) await sleep(backoff.next(failure), signal, true);
    while (!signal.aborted) {
      let applied = false;
      let streams = true;
      let error: Error | undefined;
      // The deadline covers connecting; once the headers arrive, the idle
      // timeout watches the stream instead.
      const d = deadline(this.#timeout, signal);
      try {
        let res: Response;
        // A watch's answer that is not an event stream, read in full.
        let answer: unknown;
        try {
          const query = feed.query ? `?${feed.query}&watch=true` : '?watch=true';
          res = await this.#fetch(this.url(route, query), this.#init(init, 'text/event-stream', d.signal));
          if (!res.ok) throw await errorFrom(res);
          if (!isEventStream(res)) {
            // A server that predates streaming ignores ?watch=true and
            // answers with the data. Anything else (a proxy's sign-in page,
            // say) is closed: an unread body holds its connection open, and
            // a browser has only six per server over HTTP/1.1.
            if (res.headers.get('Content-Type')?.includes('json')) answer = await res.json().catch(() => undefined);
            else res.body?.cancel().catch(() => {});
          }
        } catch (e) {
          throw d.expired() ? d.error() : e;
        } finally {
          d.clear();
        }
        if (!isEventStream(res)) {
          streams = !this.#answered(answer, res, feed, signal);
          if (streams) throw new RealmError('the server did not return an event stream', res.status);
          monitor.refreshed();
        } else {
          feed.open?.();
          await readEvents(
            res.body!,
            (ev) => {
              if (signal.aborted) return;
              try {
                if (!feed.event(ev.event, ev.data, parseRevision(ev.id))) return;
              } catch (e) {
                if (e instanceof NotSubtreeError) throw e;
                // The stream stays open, and the last data in use.
                const notJSON = e instanceof SyntaxError;
                monitor.failed(
                  notJSON ? new RealmError('the server sent an event that is not JSON') : asError(e),
                  'stream',
                );
                return;
              }
              monitor.succeeded();
              if (applied) return;
              applied = true;
              failures = 0;
              backoff.reset();
              stopPolling();
            },
            idleTimeout,
          );
        }
      } catch (e) {
        if (signal.aborted) return;
        error = asError(e);
        monitor.failed(error, 'stream');
      } finally {
        d.dispose();
      }
      if (signal.aborted) return;
      if (!streams) {
        startPolling();
        await sleep(jitter(streamRetryAfterFallback), signal, false);
        continue;
      }
      if (applied) {
        failingSince = Date.now();
        pollWhenDown();
      } else {
        failures++;
        if (failures >= fallbackAttempts) startPolling();
      }
      await sleep(backoff.next(error), signal, true);
    }
  }

  // answered applies body, a watch's answer that is not an event stream, to
  // feed when it is the data a request would return (the server predates
  // streaming), reporting whether it was.
  #answered(body: unknown, res: Response, feed: Feed, signal: AbortSignal): boolean {
    if (!isRecord(body) || signal.aborted) return false;
    try {
      feed.set(body.data, parseRevision(res.headers.get(revisionHeader)));
      return true;
    } catch {
      return false;
    }
  }

  // poll calls load every interval milliseconds (give or take a tenth, at
  // random) until signal aborts. Until the feed has data (failure is why the
  // first load failed) and, as the main refresh, after any failure, it
  // retries sooner, with backoff. As a failing stream's fallback it is not
  // the main refresh: the stream retries on its own, so once the feed has
  // data, polling keeps to the interval, holding off as long as a failure
  // asks (holdOff), and its successes keep the data current without counting
  // as the stream's recovery. Its first poll comes at once when the feed has
  // no data, and otherwise once the data is a minute (or the interval, if
  // shorter) old, rather than a whole interval after the stream went down. All
  // as in the Go SDK.
  async #poll(
    load: (signal: AbortSignal) => Promise<void>,
    interval: number,
    signal: AbortSignal,
    state: FollowState,
    monitor: Monitor,
    failure: Error | undefined,
    main: boolean,
  ): Promise<void> {
    const backoff = new Backoff();
    // The next wait (undefined: the interval), and whether it is a backoff.
    let wait: number | undefined;
    let retrying = false;
    if (!main) wait = state.loaded ? state.refreshed + Math.min(fallbackDelay, interval) - Date.now() : 0;
    else if (failure) [wait, retrying] = [backoff.next(failure, interval), true];
    while (!signal.aborted) {
      // a timer would wait a millisecond at least
      const ms = wait ?? jitter(interval);
      if (ms > 0) await sleep(ms, signal, retrying);
      if (signal.aborted) return;
      try {
        await load(signal);
      } catch (e) {
        if (signal.aborted) return;
        const error = asError(e);
        monitor.failed(error, 'requests');
        retrying = main || !state.loaded;
        wait = retrying ? backoff.next(error, interval) : Math.max(jitter(interval), holdOff(error));
        continue;
      }
      if (signal.aborted) return;
      wait = undefined;
      retrying = false;
      backoff.reset();
      if (main) monitor.succeeded();
      else monitor.refreshed();
    }
  }
}

/**
 * Capped exponential backoff with jitter, as in the Go SDK (retryPolicy), so
 * that clients retrying after the same outage spread out instead of arriving
 * together: each delay is a random value in [d/2, d) for the current step d.
 * After a transient failure, d doubles from a second up to 30 seconds, and a
 * delay is never shorter than the wait a Retry-After header asked for. After
 * a refusal (401 or 403), a 404, or a server that does not serve subtrees,
 * which retrying soon would not fix, d doubles from a minute up to five,
 * on a step of its own.
 */
export class Backoff {
  #fast = initialBackoff;
  #slow = initialSlowBackoff;

  /**
   * The delay before retrying after error (the latest failure, if any). A
   * transient failure's is at most cap milliseconds, unless Retry-After asks
   * for more.
   */
  next(error?: Error, cap = Infinity): number {
    if (slow(error)) {
      const d = this.#slow;
      this.#slow = Math.min(d * 2, maxSlowBackoff);
      return spread(d);
    }
    const d = Math.min(this.#fast, cap);
    this.#fast = Math.min(this.#fast * 2, maxBackoff);
    const retryAfter = error instanceof RealmError ? (error.retryAfter ?? 0) : 0;
    return Math.max(spread(d), retryAfter);
  }

  /** Starts over from the shortest delays, after a success. */
  reset(): void {
    this.#fast = initialBackoff;
    this.#slow = initialSlowBackoff;
  }
}

// spread returns a random delay in [d/2, d).
function spread(d: number): number {
  return d / 2 + Math.random() * (d / 2);
}

// slow reports whether error is one that retrying soon would not fix: the
// server refused the key (401 or 403), has no such chamber (404), or does
// not serve subtrees.
function slow(error: Error | undefined): boolean {
  if (error instanceof NotSubtreeError) return true;
  const status = error instanceof RealmError ? error.status : undefined;
  return status === 401 || status === 403 || status === 404;
}

// holdOff is the least a fallback poll that failed with error waits before
// polling again, once the feed has data: a minute after a failure retrying
// soon would not fix (see slow), else what a Retry-After asked for.
function holdOff(error: Error): number {
  if (slow(error)) return initialSlowBackoff;
  return error instanceof RealmError ? (error.retryAfter ?? 0) : 0;
}

/**
 * Spreads interval by up to a tenth either way, at random, as the Go SDK
 * does, so that clients polling on the same interval drift apart.
 */
export function jitter(interval: number): number {
  return interval * (0.9 + Math.random() * 0.2);
}

/**
 * Limits the tests lower, to run in milliseconds; not part of the package's
 * API (index.ts does not export it).
 */
export const limits = {
  // The shortest polling interval, as the Go SDK's MinPollingInterval:
  // polling more often would flood the server.
  minPollingInterval: 1_000,
};

/**
 * Returns the polling interval to use: fallback when interval is not a
 * positive number of milliseconds, and otherwise interval, raised to a
 * second at least, as in the Go SDK.
 */
export function pollingInterval(interval: number | undefined, fallback: number): number {
  return typeof interval === 'number' && interval > 0 ? Math.max(interval, limits.minPollingInterval) : fallback;
}

// isEventStream reports whether res is an event stream.
function isEventStream(res: Response): boolean {
  return !!res.body && !!res.headers.get('Content-Type')?.startsWith('text/event-stream');
}

async function errorFrom(res: Response, body?: unknown): Promise<RealmError> {
  if (body === undefined) body = await res.json().catch(() => undefined);
  const errors = isRecord(body) ? body.errors : undefined;
  const message = (Array.isArray(errors) ? errors.join('; ') : '') || `${res.status} ${res.statusText}`.trim();
  return new RealmError(message, res.status, retryAfter(res));
}

// retryAfter returns how long, in milliseconds, a 429 or 503 response asks
// clients to wait before retrying (its Retry-After header, in seconds or as a
// date), at most maxRetryAfter, or undefined when it does not ask.
function retryAfter(res: Response): number | undefined {
  if (res.status !== 429 && res.status !== 503) return undefined;
  const value = res.headers.get('Retry-After')?.trim();
  if (!value) return undefined;
  const ms = /^\d+$/.test(value) ? Number(value) * 1000 : Date.parse(value) - Date.now();
  return Number.isNaN(ms) ? undefined : Math.min(Math.max(ms, 0), maxRetryAfter);
}

export function asError(e: unknown): Error {
  return e instanceof Error ? e : new Error(String(e));
}

// The largest delay setTimeout supports.
const maxTimeout = 2_147_483_647;

interface Deadline {
  /** Aborts when the parent signal does, or when time runs out. */
  signal: AbortSignal;
  /** Whether time ran out. */
  expired(): boolean;
  /** The error to report when time ran out. */
  error(): RealmError;
  /** Stops the clock; the signal still follows its parent. */
  clear(): void;
  /** Stops the clock and detaches from the parent signal. */
  dispose(): void;
}

// deadline returns a signal that aborts with parent or after ms milliseconds
// (never, when ms is 0). It is AbortSignal.any with AbortSignal.timeout, which
// older browsers lack, plus a clock that can be stopped.
function deadline(ms: number, parent?: AbortSignal): Deadline {
  const controller = new AbortController();
  let expired = false;
  const error = () => new RealmError(`the realm server did not respond within ${ms} ms`);
  const follow = () => controller.abort(parent?.reason);
  if (parent?.aborted) follow();
  else parent?.addEventListener('abort', follow, { once: true });
  const timer =
    ms > 0 && ms <= maxTimeout
      ? setTimeout(() => {
          expired = true;
          controller.abort(error());
        }, ms)
      : undefined;
  const clear = () => clearTimeout(timer);
  return {
    signal: controller.signal,
    expired: () => expired,
    error,
    clear,
    dispose() {
      clear();
      parent?.removeEventListener('abort', follow);
    },
  };
}

interface OnlineTarget {
  addEventListener?: (type: 'online', listener: () => void) => void;
  removeEventListener?: (type: 'online', listener: () => void) => void;
}

// sleep waits ms milliseconds, or until signal aborts. With wakeOnline, a
// browser's online event ends it early, so a client that was offline
// reconnects soon after the network is back: within a second, at random, so
// that the clients on a network that comes back do not all reconnect at once.
function sleep(ms: number, signal: AbortSignal, wakeOnline: boolean): Promise<void> {
  return new Promise((resolve) => {
    const target = globalThis as OnlineTarget;
    const online = wakeOnline && typeof target.addEventListener === 'function';
    const end = Date.now() + ms;
    let timer = setTimeout(done, Math.min(ms, maxTimeout));
    signal.addEventListener('abort', done, { once: true });
    if (online) target.addEventListener!('online', wake);
    function wake() {
      target.removeEventListener?.('online', wake);
      clearTimeout(timer);
      timer = setTimeout(done, Math.min(Math.random() * initialBackoff, Math.max(end - Date.now(), 0)));
    }
    function done() {
      clearTimeout(timer);
      signal.removeEventListener('abort', done);
      if (online) target.removeEventListener?.('online', wake);
      resolve();
    }
  });
}
