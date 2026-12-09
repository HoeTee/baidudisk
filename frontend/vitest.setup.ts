import '@testing-library/jest-dom/vitest';
import { cleanup } from '@testing-library/react';
import { afterEach } from 'vitest';

afterEach(() => {
  cleanup();
});

// jsdom's Blob.slice() returns a Blob without the async read methods the
// upload engine relies on; FileReader is the standard fill-in.
if (typeof Blob !== 'undefined' && typeof Blob.prototype.arrayBuffer !== 'function') {
  const read = (blob: Blob, mode: 'readAsArrayBuffer' | 'readAsText') =>
    new Promise<string | ArrayBuffer>((resolve, reject) => {
      const reader = new FileReader();
      reader.onload = () => resolve(reader.result as string | ArrayBuffer);
      reader.onerror = () => reject(reader.error);
      reader[mode](blob);
    });
  Blob.prototype.arrayBuffer = function (this: Blob) {
    return read(this, 'readAsArrayBuffer') as Promise<ArrayBuffer>;
  };
  Blob.prototype.text = function (this: Blob) {
    return read(this, 'readAsText') as Promise<string>;
  };
}

if (!globalThis.matchMedia) {
  Object.defineProperty(globalThis, 'matchMedia', {
    writable: true,
    value: (query: string) => ({
      matches: false,
      media: query,
      onchange: null,
      addListener: () => {},
      removeListener: () => {},
      addEventListener: () => {},
      removeEventListener: () => {},
      dispatchEvent: () => false
    })
  });
}
