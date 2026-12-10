// Minimal service worker: it makes the page installable and never caches
// anything, because the page, the API and the stream must always be live.
self.addEventListener('install', () => self.skipWaiting());
self.addEventListener('activate', (e) => e.waitUntil(self.clients.claim()));
self.addEventListener('fetch', () => {});
