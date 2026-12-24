import { describe, expect, it } from 'vitest';
import { ApiError, MSG_UNAVAILABLE, apiError, isOutage, parseRetryAfter, readReply, waitPhrase } from './api-error';

const reply = (body: string, status: number, headers: Record<string, string> = {}) => new Response(body, { status, headers });
const refused = async (res: Response) => { try { await readReply(res); } catch (e) { return e as ApiError; } throw new Error('expected a refusal'); };

describe('readReply', () => {
  it('reads the structured envelope', async () => {
    const e = await refused(reply(JSON.stringify({ error: { code: 'BAD_REQUEST', message: 'email is invalid', param: 'email', requestId: 'req-1' }, extra: 1 }), 400));
    expect(e).toMatchObject({ status: 400, message: 'email is invalid', code: 'BAD_REQUEST', param: 'email', requestId: 'req-1' });
    expect(e.body).toMatchObject({ extra: 1 });
  });

  it('reads the older text error', async () => {
    expect(await refused(reply('{"error":"not found"}', 404))).toMatchObject({ status: 404, message: 'not found', code: undefined });
  });

  it('never shows an object or a parser error as the message', async () => {
    expect((await refused(reply('{"error":{"unexpected":true}}', 400))).message).toBe('HTTP 400');
    expect((await refused(reply('[]', 500))).message).toBe('HTTP 500');
    expect((await refused(reply('<html>Bad gateway</html>', 502))).message).toBe(MSG_UNAVAILABLE);
    expect((await refused(reply('<html>signed in elsewhere</html>', 200))).message).toBe(MSG_UNAVAILABLE);
  });

  it('keeps how long the server asked to wait', async () => {
    expect((await refused(reply('{"error":{"message":"slow down"}}', 429, { 'retry-after': '40' }))).retryAfter).toBe(40);
    expect((await refused(reply('busy', 503, { 'retry-after': '5' }))).retryAfter).toBe(5);
    expect((await refused(reply('{}', 429))).retryAfter).toBeUndefined();
  });

  it('gives an empty good answer as an empty object', async () => {
    expect(await readReply(reply('', 200))).toEqual({});
  });
});

describe('waiting', () => {
  it('understands seconds and dates', () => {
    const now = Date.parse('2026-01-01T00:00:00Z');
    expect(parseRetryAfter('120', now)).toBe(120);
    expect(parseRetryAfter('Thu, 01 Jan 2026 00:01:00 GMT', now)).toBe(60);
    expect(parseRetryAfter('Wed, 31 Dec 2025 00:00:00 GMT', now)).toBe(0);
    expect(parseRetryAfter('soon', now)).toBeNull();
    expect(parseRetryAfter(null, now)).toBeNull();
  });
  it('says it in words', () => {
    expect([1, 40, 120, undefined].map(waitPhrase)).toEqual(['in 1 second', 'in 40 seconds', 'in 2 minutes', 'in a few minutes']);
  });
});

it('tells an outage from an answer', () => {
  const err = (status: number, message = 'x') => new ApiError(status, message);
  expect([0, 408, 429, 500, 503].every((s) => isOutage(err(s)))).toBe(true);
  expect([400, 401, 403, 404].some((s) => isOutage(err(s)))).toBe(false);
  expect(isOutage(err(200, MSG_UNAVAILABLE))).toBe(true);
});

// Found by the first-run browser flow: the claim's refusal showed its issue list, as JSON, to the visitor.
it('reads a ZodError body as the field and its reason, never as JSON to show', () => {
  const issues = [{ code: 'invalid_format', path: ['email'], message: 'Invalid email address' }];
  const e = apiError(400, { success: false, error: { name: 'ZodError', message: JSON.stringify(issues, null, 2) } }, 'HTTP 400');
  expect([e.param, e.message]).toEqual(['email', 'Invalid email address']);
  expect(apiError(400, { error: { name: 'ZodError', message: 'not json' } }, 'HTTP 400').message).toBe('The server did not accept what was sent.');
});

// Found by the first-run browser flow: with the engine stopped the screen said "HTTP 502".
it('says unavailable for a proxy answering for a stopped server with an empty body', async () => {
  for (const status of [502, 503, 504]) expect((await refused(reply('', status))).message).toBe(MSG_UNAVAILABLE);
  expect((await refused(reply(JSON.stringify({ error: { message: 'SELLRIGHT_MASTER_KEY is not configured' } }), 503))).message).toBe('SELLRIGHT_MASTER_KEY is not configured');
});
