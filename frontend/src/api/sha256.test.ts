import { describe, expect, it } from 'vitest';
import { Sha256, sha256Hex, sha256HexStream, toHex } from './sha256';

const enc = (s: string) => new TextEncoder().encode(s);

describe('Sha256', () => {
  it('matches known vectors', () => {
    expect(toHex(new Sha256().update(enc('')).digest())).toBe('e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855');
    expect(toHex(new Sha256().update(enc('abc')).digest())).toBe('ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad');
    expect(toHex(new Sha256().update(enc('The quick brown fox jumps over the lazy dog')).digest())).toBe(
      'd7a8fbb307d7809469ca9abcb0082e4f8d5651e46d3cdb762d02d0bf37c9e592'
    );
  });

  it('is incremental: chunked updates equal a single update across block boundaries', () => {
    const data = new Uint8Array(1000).map((_, i) => (i * 7 + 3) & 0xff);
    const whole = toHex(new Sha256().update(data).digest());
    for (const size of [1, 7, 55, 56, 63, 64, 65, 128, 999]) {
      const h = new Sha256();
      for (let o = 0; o < data.length; o += size) h.update(data.subarray(o, Math.min(o + size, data.length)));
      expect(toHex(h.digest())).toBe(whole);
    }
  });
});

describe('sha256Hex / sha256HexStream', () => {
  it('hashes buffers with the native path when available and otherwise', async () => {
    expect(await sha256Hex(enc('abc'))).toBe('ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad');
  });

  it('streams a Blob in slices and matches the whole-buffer digest', async () => {
    const bytes = new Uint8Array(5 * 1024 * 1024 + 17).map((_, i) => (i * 31) & 0xff);
    const blob = new Blob([bytes]);
    const whole = await sha256Hex(bytes);
    expect(await sha256HexStream(blob, undefined, 1024 * 1024)).toBe(whole);
    expect(await sha256HexStream(blob, undefined, 64 * 1024 * 1024)).toBe(whole);
  });

  it('honours an aborted signal', async () => {
    const blob = new Blob([new Uint8Array(9 * 1024 * 1024)]);
    const controller = new AbortController();
    controller.abort(new Error('stop'));
    await expect(sha256HexStream(blob, controller.signal, 1024 * 1024)).rejects.toThrow('stop');
  });
});
