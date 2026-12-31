/** One server-sent event. */
export interface ServerSentEvent {
  event: string;
  data: string;
  /** The event's own id field, if it had one; ids do not carry over between events. */
  id?: string;
}

/** Whether text is longer than max bytes, as UTF-8. */
export function tooLarge(text: string, max: number): boolean {
  if (text.length > max) return true;
  // a UTF-16 code unit is at most three bytes, so most texts need no encoding
  return text.length * 3 > max && new TextEncoder().encode(text).byteLength > max;
}

/**
 * Reads server-sent events from body until it ends, calling onEvent for each.
 * It rejects when no bytes (events or heartbeats) arrive for idleTimeout
 * milliseconds, so a silently dead connection is noticed, and when the data
 * of an event is larger than max bytes.
 */
export async function readEvents(
  body: ReadableStream<Uint8Array>,
  onEvent: (event: ServerSentEvent) => void,
  idleTimeout: number,
  max: number,
): Promise<void> {
  const reader = body.getReader();
  const decoder = new TextDecoder();
  let buffer = '';
  let event = '';
  let id: string | undefined;
  let data: string[] = [];
  // The length of data's lines.
  let held = 0;

  const refuse = () => new Error(`the server sent an event larger than ${max} bytes`);
  const line = (l: string) => {
    if (l === '') {
      const text = data.join('\n');
      if (tooLarge(text, max)) throw refuse();
      if (data.length > 0) onEvent({ event: event || 'message', data: text, id });
      event = '';
      id = undefined;
      data = [];
      held = 0;
      return;
    }
    if (l[0] === ':') return; // comment, such as a heartbeat
    const colon = l.indexOf(':');
    const field = colon === -1 ? l : l.slice(0, colon);
    let value = colon === -1 ? '' : l.slice(colon + 1);
    if (value[0] === ' ') value = value.slice(1);
    if (field === 'event') event = value;
    else if (field === 'data') {
      data.push(value);
      held += value.length;
    } else if (field === 'id') id = value;
  };

  try {
    for (;;) {
      const { value, done } = await withTimeout(reader.read(), idleTimeout);
      if (done) return;
      buffer += decoder.decode(value, { stream: true });
      for (;;) {
        const m = /\r\n|\n|\r/.exec(buffer);
        // A trailing "\r" may be the first half of a "\r\n" split across chunks.
        if (!m || (m[0] === '\r' && m.index === buffer.length - 1)) break;
        line(buffer.slice(0, m.index));
        buffer = buffer.slice(m.index + m[0].length);
      }
      // refused before it has all arrived, so that what is held stays bounded
      if (held + buffer.length > max) throw refuse();
    }
  } finally {
    reader.cancel().catch(() => {});
  }
}

function withTimeout<T>(p: Promise<T>, ms: number): Promise<T> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const timeout = new Promise<never>((_, reject) => {
    timer = setTimeout(() => reject(new Error(`no data from the event stream for ${ms} ms`)), ms);
  });
  return Promise.race([p, timeout]).finally(() => clearTimeout(timer));
}
