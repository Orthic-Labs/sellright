import { describe, expect, it } from 'vitest';
import { normalizeStorefrontUrl } from './storefront-url.js';

describe('normalizeStorefrontUrl', () => {
  it('accepts https and strips the trailing slash, path prefix kept', () => {
    expect(normalizeStorefrontUrl('https://shop.example.com/')).toBe('https://shop.example.com');
    expect(normalizeStorefrontUrl(' https://shop.example.com/store/ ')).toBe('https://shop.example.com/store');
  });
  it('allows plain http only on loopback hosts', () => {
    expect(normalizeStorefrontUrl('http://127.0.0.1:4398')).toBe('http://127.0.0.1:4398');
    expect(normalizeStorefrontUrl('http://localhost:4300/')).toBe('http://localhost:4300');
    expect(normalizeStorefrontUrl('http://shop.example.com')).toBeNull();
  });
  it('rejects junk, other schemes, credentials, query and fragments', () => {
    for (const bad of ['', 'shop.example.com', 'ftp://shop.example.com', 'javascript:alert(1)', 'https://u:p@shop.example.com', 'https://shop.example.com/?a=1', 'https://shop.example.com/#x']) {
      expect(normalizeStorefrontUrl(bad), bad).toBeNull();
    }
  });
  it('rejects hosts the URL parser allows but no shop has, and shorthand IPv4', () => {
    for (const bad of ['https://a"b.example', "https://a'b.example", 'https://a!b.example', 'https://{x}.example', 'https://a..b', 'https://a.1b', 'http://127.1', 'https://1.2.3']) {
      expect(normalizeStorefrontUrl(bad), bad).toBeNull();
    }
    expect(normalizeStorefrontUrl('https://U@Shop.Example.COM.:8443/a')).toBeNull();
    expect(normalizeStorefrontUrl('https://192.0.2.7:443/a')).toBe('https://192.0.2.7/a');
    expect(normalizeStorefrontUrl('http://[::1]:4300')).toBe('http://[::1]:4300');
    expect(normalizeStorefrontUrl('https://b\u00fccher.example')).toBe('https://xn--bcher-kva.example');
  });
});
