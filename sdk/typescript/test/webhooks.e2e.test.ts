import { createServer, type IncomingHttpHeaders, type Server } from 'node:http';
import { Webhook } from 'standardwebhooks';
import { afterAll, beforeAll, describe, expect, it } from 'vitest';
import type { WebhookMessage } from '../src/index.js';
import { check } from './contract.js';
import { defined } from './defined.js';

// A website, and a real realm server whose config has a webhook that calls
// it (scripts/e2e.sh starts the server): the calls verify with a Standard
// Webhooks library, and are as the OpenAPI document says.
const address = process.env.REALM_E2E_ADMIN_ADDRESS;
const adminKey = process.env.REALM_E2E_ADMIN_KEY;
const port = process.env.REALM_E2E_WEBHOOK_PORT;
const secret = process.env.REALM_E2E_WEBHOOK_SECRET ?? '';

interface Call {
  method: string;
  headers: IncomingHttpHeaders;
  body: string;
}

describe.skipIf(!address || !adminKey || !port || !secret)('a website with a webhook', () => {
  let website: Server;
  // the statuses the website answers the next calls with, then 204
  const answers: number[] = [];
  const calls: Call[] = [];
  let received = () => {};

  beforeAll(async () => {
    website = createServer((req, res) => {
      let body = '';
      req.on('data', (chunk: Buffer) => (body += chunk.toString()));
      req.on('end', () => {
        calls.push({ method: defined(req.method), headers: req.headers, body });
        res.writeHead(answers.shift() ?? 204).end();
        received();
      });
    });
    await new Promise<void>((resolve) => website.listen(Number(port), '127.0.0.1', resolve));
  });
  afterAll(() => new Promise((resolve) => website.close(resolve)));

  /** The first n calls, once the website has received them. */
  const receive = async (n: number): Promise<Call[]> => {
    while (calls.length < n) await new Promise<void>((resolve) => (received = resolve));
    return calls.slice(0, n);
  };

  it('is called again until it answers, about changes at, below, and above its path', { timeout: 30_000 }, async () => {
    answers.push(503);
    for (const path of ['webhooks/', 'webhooks/site/b/', 'webhooks/site/a/', 'webhooks/other/']) {
      const res = await fetch(`${address}/v1/chambers/${path}`, {
        method: 'POST',
        headers: { Authorization: `Bearer ${adminKey}` },
        body: '{"rules":{}}',
      });
      expect(res.status).toBe(201);
    }

    const [a, b] = await receive(2);
    const first = defined(a);
    const second = defined(b);
    for (const { method, headers, body } of [first, second]) {
      expect(method).toBe('POST');
      expect(headers['content-type']).toBe('application/json');
      const message = new Webhook(secret).verify(body, headers as Record<string, string>) as WebhookMessage;
      expect(message.type).toBe('chambers.changed');
      // the change above its path reaches everything at and below it
      expect(message.data.paths).toEqual(['/webhooks/site/']);
      expect(Math.abs(Date.now() - Date.parse(message.timestamp))).toBeLessThan(60_000);

      const operation = ['webhooks', 'chambers.changed', 'post'];
      expect(await check(message, ...operation, 'requestBody', 'content', 'application/json', 'schema')).toEqual([]);
      for (const [i, name] of ['webhook-id', 'webhook-timestamp', 'webhook-signature'].entries()) {
        expect(await check(headers[name], ...operation, 'parameters', String(i), 'schema')).toEqual([]);
      }
    }
    expect(second.headers['webhook-id']).toBe(first.headers['webhook-id']);
    expect(() => new Webhook(`whsec_${btoa('another secret of 24 byte')}`).verify(first.body, first.headers as Record<string, string>)).toThrow();
  });
});
