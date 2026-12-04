// Service worker of the installed panel. It only receives push messages and opens the panel when one is tapped:
// pages and API answers are never cached here, so the panel is always the current one.
self.addEventListener('install', () => self.skipWaiting())
self.addEventListener('activate', (e) => e.waitUntil(self.clients.claim()))

self.addEventListener('push', (event) => {
  let m = {}
  try {
    m = event.data ? event.data.json() : {}
  } catch {
    m = { body: event.data ? event.data.text() : '' }
  }
  event.waitUntil(
    self.registration.showNotification(m.title || 'Whitelist Panel', {
      body: m.body || '',
      tag: m.tag || undefined,
      icon: '/icon-192.png',
      badge: '/icon-192.png',
      data: { url: m.url || '/' },
    }),
  )
})

self.addEventListener('notificationclick', (event) => {
  event.notification.close()
  const target = new URL((event.notification.data && event.notification.data.url) || '/', self.location.origin).href
  event.waitUntil(
    self.clients.matchAll({ type: 'window', includeUncontrolled: true }).then((wins) => {
      for (const w of wins) {
        if (w.url.startsWith(self.location.origin) && 'focus' in w) {
          return w.focus().then((c) => ('navigate' in c ? c.navigate(target) : c))
        }
      }
      return self.clients.openWindow(target)
    }),
  )
})
