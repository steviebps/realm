import { STATUS_CODES } from 'node:http';
import { asError } from '../src/transport.js';

// The responses of the scripted servers in sdk/conformance/refresh.json, which
// describes them, and client.json.

interface ScriptedEvent {
  event: string;
  chamber?: string;
  data?: string;
  at: number;
}

/** A response as a case writes it. */
export interface ScriptedResponse {
  chamber?: string;
  status?: number;
  headers?: Record<string, string>;
  body?: string;
  events?: ScriptedEvent[];
  close?: number;
  silent?: boolean;
  hang?: boolean;
}

/** The chamber whose string flag msg is value. */
const msgChamber = (value: string) => JSON.stringify({ rules: { msg: { type: 'string', value } } });

/** The response r describes; a stream's writes are scheduled on the (fake) clock. */
export function answer(
  r: ScriptedResponse,
  signal: AbortSignal | null | undefined,
): Response | Promise<Response> {
  if (r.hang) {
    return new Promise((_, reject) => {
      signal?.addEventListener('abort', () => reject(asError(signal.reason)), { once: true });
    });
  }
  const json = { 'Content-Type': 'application/json' };
  if (r.chamber !== undefined) return new Response(`{"data":${msgChamber(r.chamber)}}`, { headers: json });
  if (r.status !== undefined) {
    return new Response(JSON.stringify({ errors: [STATUS_CODES[r.status]] }), {
      status: r.status,
      headers: { ...json, ...r.headers },
    });
  }
  if (r.body !== undefined) return new Response(r.body, { headers: json });
  const encoder = new TextEncoder();
  const timers: ReturnType<typeof setTimeout>[] = [];
  let beat: ReturnType<typeof setInterval> | undefined;
  let halt = () => {};
  const body = new ReadableStream<Uint8Array>({
    start(controller) {
      const write = (text: string) => controller.enqueue(encoder.encode(text));
      halt = () => {
        timers.forEach(clearTimeout);
        clearInterval(beat);
      };
      for (const ev of r.events ?? []) {
        const data = ev.chamber !== undefined ? msgChamber(ev.chamber) : ev.data;
        timers.push(setTimeout(() => write(`event: ${ev.event}\ndata: ${data}\n\n`), ev.at));
      }
      if (!r.silent) beat = setInterval(() => write(': ping\n\n'), 30_000);
      if (r.close !== undefined) {
        timers.push(
          setTimeout(() => {
            halt();
            controller.close();
          }, r.close),
        );
      }
      signal?.addEventListener(
        'abort',
        () => {
          halt();
          controller.error(signal.reason);
        },
        { once: true },
      );
    },
    cancel: () => halt(),
  });
  return new Response(body, {
    headers: { 'Content-Type': 'text/event-stream' },
  });
}
