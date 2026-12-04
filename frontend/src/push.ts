import { api } from './api'
import type { PushDevice } from './types'

// Web Push from the browser's side: subscribing this device and telling the panel about it.

export const pushSupported = () => 'serviceWorker' in navigator && 'PushManager' in window && 'Notification' in window

// An installed web app (Home Screen on iPhone) runs without the browser's address bar.
export const isStandalone = () =>
  window.matchMedia('(display-mode: standalone)').matches || (navigator as Navigator & { standalone?: boolean }).standalone === true

export const isIOS = () => /iPad|iPhone|iPod/.test(navigator.userAgent) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1)

function keyBytes(b64: string): Uint8Array<ArrayBuffer> {
  const pad = '='.repeat((4 - (b64.length % 4)) % 4)
  const raw = atob((b64 + pad).replace(/-/g, '+').replace(/_/g, '/'))
  const out = new Uint8Array(new ArrayBuffer(raw.length))
  for (let i = 0; i < raw.length; i++) out[i] = raw.charCodeAt(i)
  return out
}

// The id the panel gives a device: the first 8 bytes of the SHA-256 of its endpoint, in hex.
export async function deviceId(endpoint: string): Promise<string> {
  const d = await crypto.subtle.digest('SHA-256', new TextEncoder().encode(endpoint))
  return [...new Uint8Array(d).slice(0, 8)].map((b) => b.toString(16).padStart(2, '0')).join('')
}

async function registration() {
  return (await navigator.serviceWorker.getRegistration('/')) ?? (await navigator.serviceWorker.register('/sw.js'))
}

// The subscription of this browser, or null.
export async function currentSubscription(): Promise<PushSubscription | null> {
  if (!pushSupported()) return null
  const reg = await registration()
  await navigator.serviceWorker.ready
  return reg.pushManager.getSubscription()
}

export function deviceLabel(): string {
  const ua = navigator.userAgent
  const os = /iPhone/.test(ua) ? 'iPhone' : /iPad/.test(ua) ? 'iPad' : /Android/.test(ua) ? 'Android' : /Windows/.test(ua) ? 'Windows' : /Mac/.test(ua) ? 'Mac' : 'Устройство'
  return isStandalone() ? `${os} (приложение)` : `${os} (браузер)`
}

// Asks for permission (this must run from a tap), subscribes and registers the device in the panel.
export async function enablePush(publicKey: string): Promise<PushDevice> {
  const perm = await Notification.requestPermission()
  if (perm !== 'granted') throw new Error(perm === 'denied' ? 'Уведомления запрещены для этого сайта в настройках телефона.' : 'Разрешение не получено.')
  const reg = await registration()
  await navigator.serviceWorker.ready
  let sub = await reg.pushManager.getSubscription()
  if (!sub) sub = await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: keyBytes(publicKey) })
  const j = sub.toJSON()
  if (!j.endpoint || !j.keys?.p256dh || !j.keys?.auth) throw new Error('Браузер не выдал ключи подписки.')
  return api<PushDevice>('/api/push', { method: 'POST', body: { endpoint: j.endpoint, p256dh: j.keys.p256dh, auth: j.keys.auth, label: deviceLabel() } })
}

// Removes this device from the panel and cancels the browser's subscription.
export async function disablePush(id: string): Promise<void> {
  await api(`/api/push/${id}`, { method: 'DELETE' }).catch(() => undefined)
  const sub = await currentSubscription()
  if (sub) await sub.unsubscribe().catch(() => undefined)
}
