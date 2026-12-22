// Served instead of sw.js when offline use is turned off (MISE_OFFLINE=false):
// deletes every offline copy on the device and removes the service worker.
self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (event) =>
  event.waitUntil(
    (async () => {
      for (const name of await caches.keys()) if (name.startsWith("mise-")) await caches.delete(name);
      await self.registration.unregister();
    })(),
  ),
);
