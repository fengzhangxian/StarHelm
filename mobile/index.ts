import * as ExpoCrypto from 'expo-crypto';
import { registerRootComponent } from 'expo';

// Polyfill WebCrypto getRandomValues for React Native Hermes before loading @noble/* crypto primitives.
const g = globalThis as unknown as {
  crypto?: { getRandomValues?: <T extends ArrayBufferView>(arr: T) => T };
};
if (!g.crypto || typeof g.crypto.getRandomValues !== 'function') {
  g.crypto = {
    ...(g.crypto || {}),
    getRandomValues<T extends ArrayBufferView>(arr: T): T {
      const view = new Uint8Array(arr.buffer, arr.byteOffset, arr.byteLength);
      ExpoCrypto.getRandomValues(view);
      return arr;
    },
  };
}

import App from './App';

registerRootComponent(App);
