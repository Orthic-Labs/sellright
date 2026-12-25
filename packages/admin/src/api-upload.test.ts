// @vitest-environment jsdom
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { uploadAsset } from './api';

const file = new File(['photograph'], 'DSC 1.jpg', { type: 'image/jpeg' });
const row = { id: 'a1', path: 's/a.webp', url: '/assets/s/a.webp', width: 2048, height: 1365, alt: null };
const reply = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } });
const link = { direct: true, id: 'u1', url: 'https://storage.example.com/b/k?X-Amz-Signature=x', contentType: 'application/octet-stream' };
const net = vi.fn();
const asked = () => net.mock.calls.map(([url, init]) => `${init?.method} ${String(url).replace(/^.*\/v1\/admin/, '')}`);

beforeEach(() => { net.mockReset(); vi.stubGlobal('fetch', net); });
afterEach(() => vi.unstubAllGlobals());

it('sends the file through the server when the store has no bucket', async () => {
  net.mockResolvedValueOnce(reply({ direct: false })).mockResolvedValueOnce(reply(row, 201));
  expect(await uploadAsset(file)).toEqual(row);
  expect(asked()).toEqual(['POST /assets/uploads', 'POST /assets']);
  expect(net.mock.calls[1]![1].body).toBeInstanceOf(FormData);
});

it('sends the file straight to the bucket, without the session', async () => {
  net.mockResolvedValueOnce(reply(link)).mockResolvedValueOnce(new Response(null)).mockResolvedValueOnce(reply(row));
  expect(await uploadAsset(file, 'A street', true)).toEqual(row);
  expect(asked()).toEqual(['POST /assets/uploads', `PUT ${link.url}`, 'POST /assets/uploads/u1/finish']);
  expect(JSON.parse(net.mock.calls[0]![1].body)).toEqual({ name: 'DSC 1.jpg', size: file.size });
  expect(net.mock.calls[1]![1]).toEqual({ method: 'PUT', headers: { 'content-type': link.contentType }, body: file, credentials: 'omit' });
  expect(JSON.parse(net.mock.calls[2]![1].body)).toEqual({ alt: 'A street', watermark: true });
});

it('says what went wrong at the bucket and finishes nothing', async () => {
  net.mockResolvedValueOnce(reply(link)).mockRejectedValueOnce(new TypeError('Failed to fetch'));
  await expect(uploadAsset(file)).rejects.toThrow(/CORS rule/);
  net.mockResolvedValueOnce(reply(link)).mockResolvedValueOnce(new Response(null, { status: 403 }));
  await expect(uploadAsset(file)).rejects.toThrow(/refused the file \(403\)/);
  expect(asked().filter((a) => a.includes('finish'))).toEqual([]);
});
