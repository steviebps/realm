import { canonicalPath } from './path.js';
import { isRecord } from './snapshot.js';
import { readEvents, tooLarge } from './sse.js';

/** Options shared by both clients. */
export interface ClientOptions {
  /**
   * The realm server, for example `https://realm.example.com`. One behind a
   * gateway can have a path, such as `https://gw.example.com/realm/`, which
   * requests keep. The constructor throws a TypeError for one without a
   * scheme and a host.
   */
  address: string;
  /** An API key, sent as a bearer token. */
  token?: string;
  /**
   * The chamber to read, for example `/prod/checkout/`. Defaults to `/`. The
   * constructor throws a TypeError for one with a `..` segment.
   */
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
   * until its headers arrive) before giving up and retrying. Zero or less
   * means the default, 15 seconds.
   */
  requestTimeout?: number;
  /**
   * Called when a refresh fails, the first load included (start rejects
   * with it too); the last known values stay in use. A failure that repeats
   * the latest one of the stream or of the polling is reported again every
   * five minutes while it lasts; each is forgotten once that refresh works
   * again, and both once the stream delivers. Defaults to console.warn, which
   * also notes with console.info when neither is failing any more. A
   * ServerClient also reports here, once each, the flags it cannot serve
   * because they use a flag type or targeting operator this version of the
   * SDK does not know. It is also called once, before the first request,
   * when an API key is sent over plain HTTP to a host that is not this
   * machine.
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
   * The position (see positionHeader) of the data held, which the next event
   * stream is asked to continue from; undefined to be sent everything.
   */
  readonly since?: string;
  /**
   * The most bytes, decompressed, a request's response may have. An event is
   * always held to maxChamberBytes.
   */
  readonly maxBytes: number;
  /**
   * Receives already-parsed data, from a request, with the server's revision
   * (see parseRevision) and position of it, if the server reported them.
   */
  set(data: unknown, revision: number | undefined, position: string | undefined): void;
  /**
   * Called when an event stream opens, before its first event, with the
   * position it was asked to continue from, if any.
   */
  open?(since: string | undefined): void;
  /**
   * Receives an event of a stream: its name, its data (JSON text), and its
   * revision (see parseRevision). It returns whether the event brought the
   * data up to date, which counts as a successful refresh; an event it
   * ignores (one of another name, or part of a snapshot still arriving)
   * returns false. An error it throws leaves the stream open, unless
   * endsStream reports otherwise.
   */
  event(name: string, raw: string, revision: number | undefined): boolean;
}

/**
 * Returns a Feed that passes a request's data, and that of the events named
 * event, to set, ignoring other events. set throws when the data is not what
 * the route serves.
 */
export function eventFeed(
  event: string,
  set: (data: unknown, revision: number | undefined) => void,
): Feed {
  return {
    maxBytes: maxChamberBytes,
    set,
    event(name, raw, revision) {
      if (name !== event) return false;
      set(JSON.parse(raw), revision);
      return true;
    },
  };
}

/** The response header carrying the server's storage revision of a read. */
const revisionHeader = 'X-Realm-Revision';

/**
 * The response header carrying the position of a read: how far through the
 * server's changes it is complete. The SDK never looks inside one, and only
 * sends it back as it was given.
 */
const positionHeader = 'X-Realm-Position';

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
   * settles; after that, resolved once any data has reached the feed, and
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

/**
 * An event stream that was to continue from the data held, and did not. What
 * it sent is applied, and the next stream asks for everything, soon after.
 */
export class ResumeError extends RealmError {}

/** Reports whether error, thrown by Feed.event, ends the event stream. */
export function endsStream(error: unknown): boolean {
  return error instanceof NotSubtreeError || error instanceof ResumeError;
}

// The constants below match the Go SDK's (pkg/refresh.go,
// internal/retry/retry.go, client/http.go).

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
const defaultRequestTimeout = 15_000;
// How often a failure that lasts is reported again.
const repeatInterval = 5 * 60_000;
// The largest chamber read, polled or streamed, and the largest error
// response, in bytes after decompression.
export const maxChamberBytes = 16 * 1024 * 1024;
const maxErrorBytes = 64 * 1024;
// A stream that goes this many attempts in a row, or this long, without
// delivering an event is helped by polling until it delivers one again.
const fallbackAttempts = 3;
const fallbackDelay = 60_000;
// How often to try the stream again after the server answered a watch with
// the data itself (it does not stream).
const streamRetryAfterFallback = 5 * 60_000;

// The state the refresh loops of one follow share.
interface FollowState {
  // Whether data has reached the feed, and when it last did.
  loaded: boolean;
  refreshed: number;
  // Why the latest refresh failed, unless one has succeeded since.
  failure: Error | undefined;
}

/**
 * A failure that says when to report it while it lasts. key tells it from
 * another failure.
 */
export class LastingFailure {
  readonly key: string;
  #reported = -Infinity;

  constructor(key: string) {
    this.key = key;
  }

  /**
   * Whether to report the failure, which has just happened (again): the first
   * time, and every five minutes after. It counts as reported when true.
   */
  due(): boolean {
    if (Date.now() - this.#reported < repeatInterval) return false;
    this.#reported = Date.now();
    return true;
  }
}

// The loops of a follow that refresh it: its requests (the first load, and
// polling) and its event stream.
type Loop = 'requests' | 'stream';

// A follow's record of how its refreshes went; see Transport.#monitor.
interface Monitor {
  // A refresh by loop failed.
  failed(error: Error, loop: Loop): void;
  // A refresh by loop brought the data up to date.
  refreshed(loop: Loop): void;
  // The stream delivered, which ends the fallback polling: neither loop is
  // failing.
  delivered(): void;
}

/** Internal settings passed to Transport by the SDK clients. */
export interface TransportConfig {
  /** Value for the User-Agent header when a request does not set one. */
  userAgent?: string;
}

// isLoopback reports whether a WHATWG URL hostname refers to this machine.
function isLoopback(hostname: string): boolean {
  const host = hostname.toLowerCase();
  if (host === 'localhost' || host.endsWith('.localhost')) return true;
  if (/^127(?:\.\d{1,3}){3}$/.test(host)) return true;
  if (host === '[::1]') return true;
  // WHATWG URL normalizes IPv4-mapped IPv6 loopback addresses to [::ffff:7fxx:xxxx].
  return /^\[::ffff:7f[0-9a-f]{2}:[0-9a-f]{1,4}\]$/.test(host);
}

/** Talks to one chamber of a realm server, or to the subtree below it. */
export class Transport {
  readonly #onError: (error: Error) => void;
  readonly #onRecover: () => void;
  readonly #fetch: typeof fetch;
  // The address, without a slash at its end.
  readonly #base: string;
  readonly #protocol: string;
  readonly #hostname: string;
  readonly #host: string;
  readonly #path: string;
  readonly #token: string | undefined;
  readonly #userAgent: string | undefined;
  readonly #timeout: number;
  #warnedPlaintext = false;

  constructor(options: ClientOptions, config?: TransportConfig) {
    const base = new URL(options.address);
    // "localhost:8080" parses, as a URL of the scheme "localhost".
    if (base.host === '') {
      throw new TypeError(`invalid address ${JSON.stringify(options.address)}: it must have a scheme and a host, such as "https://realm.example.com"`);
    }
    base.search = '';
    base.hash = '';
    this.#base = base.href.replace(/\/+$/, '');
    this.#protocol = base.protocol;
    this.#hostname = base.hostname;
    this.#host = base.host;
    this.#token = options.token;
    this.#userAgent = config?.userAgent;
    const { requestTimeout = 0 } = options;
    this.#timeout = requestTimeout > 0 ? requestTimeout : defaultRequestTimeout;
    this.#fetch = options.fetch ?? globalThis.fetch.bind(globalThis);
    if (options.onError) {
      this.#onError = options.onError;
      this.#onRecover = () => {};
    } else {
      this.#onError = (e) => console.warn('[realm]', e.message);
      this.#onRecover = () => console.info('[realm] recovered: refreshing works again');
    }
    const segments = canonicalPath(options.path ?? '/').split('/');
    // URL would resolve it, and so read another chamber than the one named.
    if (segments.includes('..')) {
      throw new TypeError(`invalid path ${JSON.stringify(options.path)}: it has a ".." segment`);
    }
    // canonical, with each segment escaped: "/prod/x%3Fy/"
    this.#path = segments.map(encodeURIComponent).join('/');
  }

  /** The URL of route for this chamber, with an optional query such as `?watch=true`. */
  url(route: 'chambers' | 'evaluate', query = ''): string {
    return `${this.#base}/v1/${route}${this.#path}${query}`;
  }

  #init(init: RequestInit, accept: string, signal: AbortSignal): RequestInit {
    const headers = new Headers(init.headers);
    headers.set('Accept', accept);
    if (this.#userAgent && !headers.has('User-Agent')) headers.set('User-Agent', this.#userAgent);
    if (this.#token && !headers.has('Authorization')) {
      if (this.#protocol === 'http:' && !isLoopback(this.#hostname) && !this.#warnedPlaintext) {
        this.#warnedPlaintext = true;
        this.report(
          new RealmError(
            `sending the realm API key over plain http to ${this.#host}, where anyone on the network path can read it; use an https address`,
          ),
        );
      }
      headers.set('Authorization', `Bearer ${this.#token}`);
    }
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
  // refreshes went; the stream and the polling share it. It reports a
  // failure to onError unless it repeats the latest failure of either loop
  // (the same status and message), and that again every five minutes, so that
  // a refused key or an outage is not reported on every retry, by every loop,
  // and two loops that fail in different ways (a sign-in page in front of the
  // server is neither JSON nor an event stream) do not take turns reporting
  // theirs. A loop's failure is forgotten once that loop refreshes, as the Go SDK
  // forgets a load's, and once neither loop is failing, the recovery is
  // noted.
  #monitor(state: FollowState): Monitor {
    // Each loop's latest failure, until it refreshes.
    const last: Record<Loop, LastingFailure | undefined> = { requests: undefined, stream: undefined };
    const failing = () => last.requests !== undefined || last.stream !== undefined;
    const current = (...loops: Loop[]) => {
      state.loaded = true;
      state.refreshed = Date.now();
      state.failure = undefined;
      const wasFailing = failing();
      for (const loop of loops) last[loop] = undefined;
      if (!wasFailing || failing()) return;
      try {
        this.#onRecover();
      } catch {
        // console.info, replaced by something that throws: not worth stopping for
      }
    };
    return {
      failed: (error, loop) => {
        state.failure = error;
        const key = `${error.name} ${error instanceof RealmError ? error.status : ''} ${error.message}`;
        const lasting = [last.requests, last.stream].find((f) => f?.key === key) ?? new LastingFailure(key);
        last[loop] = lasting;
        if (lasting.due()) this.report(error);
      },
      refreshed: current,
      delivered: () => current('requests', 'stream'),
    };
  }

  /**
   * Performs a request, with an optional query (without `?`), and returns
   * the data in the response envelope (or undefined when there is none), and
   * the server's revision (see parseRevision) and position of it. It rejects
   * when no complete response arrives within the request timeout, and when
   * the response is larger than maxBytes.
   */
  async request(
    route: 'chambers' | 'evaluate',
    init: RequestInit,
    signal?: AbortSignal,
    query = '',
    maxBytes = maxChamberBytes,
  ): Promise<{ data: unknown; revision: number | undefined; position: string | undefined }> {
    const d = deadline(this.#timeout, signal);
    try {
      const res = await this.#fetch(
        this.url(route, query ? `?${query}` : ''),
        this.#init(init, 'application/json', d.signal),
      );
      if (!res.ok) throw await errorFrom(res);
      const body = await readJSON(res, maxBytes);
      // For example, a captive portal's login page.
      if (body === undefined) throw new RealmError('the server did not return JSON', res.status);
      return { data: isRecord(body) ? body.data : undefined, ...reported(res) };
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
   * rejects when signal aborts before the first load ends, and when that load
   * fails, but then refreshing carries on in the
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
    const state: FollowState = { loaded: false, refreshed: 0, failure: undefined };
    const started = this.#follow(route, init, feed, streaming, interval, signal, state);
    return {
      started,
      current: () => {
        if (state.loaded) return Promise.resolve();
        return state.failure ? Promise.reject(state.failure) : started;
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
      const { data, revision, position } = await this.request(route, init, signal, feed.query, feed.maxBytes);
      if (signal.aborted) return;
      feed.set(data, revision, position);
      state.loaded = true;
    };
    // one monitor for the follow: the stream and its fallback polling report
    // through it, so an outage is reported once
    const monitor = this.#monitor(state);
    let failure: Error | undefined;
    try {
      await load(signal);
      state.refreshed = Date.now();
    } catch (e) {
      failure = asError(e);
      // reported as any refresh's failure is (started rejects with it too),
      // so that the recovery is noted once a refresh works
      if (!signal.aborted) monitor.failed(failure, 'requests');
    }
    if (signal.aborted) {
      if (state.loaded) return;
      throw new RealmError('the client was stopped before its first load ended');
    }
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
  // stream's failing. Each stream is asked to continue from the position feed
  // holds, if any. It reconnects with capped exponential backoff and jitter,
  // waiting at least as long as a 503's Retry-After asks; after failure (why
  // the first load failed), it backs off before the first attempt too. In a
  // browser, coming back online cuts a backoff short. An event that cannot be
  // used is reported, leaving the stream open, unless its error ends the
  // stream (see endsStream). While the stream goes three attempts in a row, or
  // a minute (a stream open all the while included), without delivering an
  // event, it runs poll as well, until one arrives. A server that answers a
  // watch with the data itself does not stream: the data is applied, and it
  // polls, trying the stream again every few minutes.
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
      const delivered = () => {
        monitor.delivered();
        if (applied) return;
        applied = true;
        failures = 0;
        backoff.reset();
        stopPolling();
      };
      let streams = true;
      let error: Error | undefined;
      // read once: a poll may replace what feed holds while the stream opens
      const since = feed.since;
      // The deadline covers connecting; once the headers arrive, the idle
      // timeout watches the stream instead.
      const d = deadline(this.#timeout, signal);
      try {
        let res: Response;
        // A watch's answer that is not an event stream, read in full.
        let answer: unknown;
        try {
          const query = feed.query ? `?${feed.query}&watch=true` : '?watch=true';
          const from = since === undefined ? '' : `&since=${encodeURIComponent(since)}`;
          res = await this.#fetch(this.url(route, query + from), this.#init(init, 'text/event-stream', d.signal));
          if (!res.ok) throw await errorFrom(res);
          if (!isEventStream(res)) {
            // A server that predates streaming ignores ?watch=true and
            // answers with the data. Anything else (a proxy's sign-in page,
            // say) is closed unread, as d is disposed.
            if (res.headers.get('Content-Type')?.includes('json')) answer = await readJSON(res, feed.maxBytes);
          }
        } catch (e) {
          throw d.expired() ? d.error() : e;
        } finally {
          d.clear();
        }
        if (!isEventStream(res)) {
          streams = !this.#answered(answer, res, feed, signal);
          if (streams) throw new RealmError('the server did not return an event stream', res.status);
          monitor.refreshed('stream');
        } else {
          feed.open?.(since);
          await readEvents(
            res.body,
            (ev) => {
              if (signal.aborted) return;
              try {
                if (feed.event(ev.event, ev.data, parseRevision(ev.id))) delivered();
              } catch (e) {
                // it did bring the data up to date, as far as it went
                if (e instanceof ResumeError) delivered();
                if (endsStream(e)) throw e;
                // The stream stays open, and the last data in use.
                const notJSON = e instanceof SyntaxError;
                monitor.failed(
                  notJSON ? new RealmError('the server sent an event that is not JSON') : asError(e),
                  'stream',
                );
              }
            },
            idleTimeout,
            maxChamberBytes,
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
      const { revision, position } = reported(res);
      feed.set(body.data, revision, position);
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
  // asks (holdOff). Its first poll comes at once when the feed has no data,
  // and otherwise once the data is a minute (or the interval, if shorter)
  // old, rather than a whole interval after the stream went down. All as in
  // the Go SDK.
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
      monitor.refreshed('requests');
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
  // The largest subtree read, in bytes after decompression: about the longest
  // string V8 can hold, so the response's text can be parsed.
  maxSubtreeBytes: 512 * 1024 * 1024,
};

/**
 * Returns the polling interval to use: fallback when interval is not a
 * positive number of milliseconds, and otherwise interval, raised to a
 * second at least, as in the Go SDK.
 */
export function pollingInterval(interval: number | undefined, fallback: number): number {
  return typeof interval === 'number' && interval > 0 ? Math.max(interval, limits.minPollingInterval) : fallback;
}

// isEventStream reports whether res is an event stream, with a body to read it
// from: a web stream, which node-fetch's is not.
function isEventStream(res: Response): res is Response & { body: NonNullable<Response['body']> } {
  return typeof res.body?.getReader === 'function' && !!res.headers.get('Content-Type')?.startsWith('text/event-stream');
}

// reported returns the revision (see parseRevision) and the position the
// server reports of what res carries.
function reported(res: Response): { revision: number | undefined; position: string | undefined } {
  return {
    revision: parseRevision(res.headers.get(revisionHeader)),
    position: res.headers.get(positionHeader) || undefined,
  };
}

// readJSON returns the JSON value res holds, or undefined when it holds none
// or could not be read in full. It rejects when res is larger than max bytes.
async function readJSON(res: Response, max: number): Promise<unknown> {
  const text = await readText(res, max).catch(() => '');
  if (text === undefined) throw new RealmError(`the response is larger than ${max} bytes`, res.status);
  try {
    return JSON.parse(text);
  } catch {
    return undefined;
  }
}

// readText returns the text of res, or undefined, without reading the rest,
// when it is larger than max bytes.
async function readText(res: Response, max: number): Promise<string | undefined> {
  if (typeof res.body?.getReader !== 'function') {
    // some fetch implementations have no web stream: React Native's has no
    // body, and node-fetch's is Node's own stream
    const text = await res.text();
    return tooLarge(text, max) ? undefined : text;
  }
  const reader = res.body.getReader();
  const decoder = new TextDecoder();
  let text = '';
  let size = 0;
  for (;;) {
    const { value, done } = await reader.read();
    if (done) return text + decoder.decode();
    size += value.byteLength;
    if (size > max) return undefined;
    text += decoder.decode(value, { stream: true });
  }
}

async function errorFrom(res: Response): Promise<RealmError> {
  // an error response too large to read is reported by its status
  const body = await readJSON(res, maxErrorBytes).catch(() => undefined);
  const errors = isRecord(body) ? body.errors : undefined;
  const message = (Array.isArray(errors) ? errors.join('; ') : '') || `${res.status} ${res.statusText}`.trim();
  return new RealmError(message, res.status, retryAfter(res));
}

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
  signal: AbortSignal;
  /** Whether time ran out. */
  expired(): boolean;
  /** The error to report when time ran out. */
  error(): RealmError;
  /** Stops the clock; the signal still follows its parent. */
  clear(): void;
  /**
   * Stops the clock, detaches from the parent signal, and aborts: a response
   * left unread holds its connection open, and a browser has only six per
   * server over HTTP/1.1.
   */
  dispose(): void;
}

// deadline returns a signal that aborts with parent or after ms milliseconds.
// It is AbortSignal.any with AbortSignal.timeout, which older browsers lack,
// plus a clock that can be stopped.
function deadline(ms: number, parent?: AbortSignal): Deadline {
  const controller = new AbortController();
  let expired = false;
  const error = () => new RealmError(`the realm server did not respond within ${ms} ms`);
  const follow = () => controller.abort(parent?.reason);
  if (parent?.aborted) follow();
  else parent?.addEventListener('abort', follow, { once: true });
  const timer = setTimeout(
    () => {
      expired = true;
      controller.abort(error());
    },
    Math.min(ms, maxTimeout),
  );
  const clear = () => clearTimeout(timer);
  return {
    signal: controller.signal,
    expired: () => expired,
    error,
    clear,
    dispose() {
      clear();
      parent?.removeEventListener('abort', follow);
      controller.abort();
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
    const end = Date.now() + ms;
    let timer = setTimeout(done, Math.min(ms, maxTimeout));
    signal.addEventListener('abort', done, { once: true });
    if (wakeOnline) target.addEventListener?.('online', wake);
    function wake() {
      target.removeEventListener?.('online', wake);
      clearTimeout(timer);
      timer = setTimeout(done, Math.min(Math.random() * initialBackoff, Math.max(end - Date.now(), 0)));
    }
    function done() {
      clearTimeout(timer);
      signal.removeEventListener('abort', done);
      target.removeEventListener?.('online', wake);
      resolve();
    }
  });
}
