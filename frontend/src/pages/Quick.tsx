import { useState } from 'react'
import { api, ApiError } from '../api'
import { Icon } from '../components/Icon'
import Qr from '../components/Qr'
import { Alert, Button, Card, CopyButton, Field, Input, PageHeader, Segmented } from '../components/ui'
import type { Client, ClientLinks, Saved } from '../types'

const GB = 1024 ** 3
type Kind = 'trial' | 'paid'

const DAYS: Record<Kind, number[]> = { trial: [1, 3, 7], paid: [30, 90, 365] }
const LIMITS = [0, 50, 100, 300] // GB, 0 = unlimited

// A name nobody has used yet, in the same shape the bot gives: trial_… for a test client, user_… for a paying one.
const autoName = (kind: Kind) => `${kind === 'trial' ? 'trial' : 'user'}_${Math.floor(10000 + Math.random() * 90000)}`

const chip = (on: boolean) =>
  `h-11 min-w-14 rounded-xl border px-2 text-sm font-medium transition-colors ${on ? 'border-accent bg-accent text-accent-ink' : 'border-line-strong bg-surface hover:bg-surface-2'}`

// Creating a client from a phone: a few taps, then the subscription link to copy or share.
export default function Quick() {
  const [kind, setKind] = useState<Kind>('trial')
  const [name, setName] = useState('')
  const [days, setDays] = useState(DAYS.trial[1])
  const [custom, setCustom] = useState('')
  const [limit, setLimit] = useState(0)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [made, setMade] = useState<{ client: Client; url: string; warning?: string } | null>(null)
  const [qr, setQr] = useState(false)

  const pickKind = (k: Kind) => {
    setKind(k)
    setDays(DAYS[k][k === 'trial' ? 1 : 0])
    setCustom('')
  }
  const effectiveDays = custom ? Number(custom) : days
  const badDays = !Number.isInteger(effectiveDays) || effectiveDays < 1 || effectiveDays > 3650

  async function create() {
    setBusy(true)
    setError('')
    try {
      const expiryAt = new Date(Date.now() + effectiveDays * 86400_000).toISOString()
      let saved: Saved<Client> | null = null
      for (let attempt = 0; attempt < 3 && !saved; attempt++) {
        try {
          saved = await api<Saved<Client>>('/api/clients', {
            method: 'POST',
            body: { email: name.trim() || autoName(kind), enable: true, trial: kind === 'trial', totalBytes: limit * GB, expiryAt },
          })
        } catch (e) {
          // A random name can collide with an existing one: try another. A name typed by hand is the person's to fix.
          if (name.trim() || !(e instanceof ApiError) || !/already exists/.test(e.message)) throw e
        }
      }
      if (!saved) throw new Error('Не удалось подобрать свободное имя, повторите.')
      const links = await api<ClientLinks>(`/api/clients/${saved.item.id}/links`)
      setMade({ client: saved.item, url: links.subscriptionUrl, warning: saved.warning })
      setQr(false)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }

  function again() {
    setMade(null)
    setName('')
    setError('')
  }

  async function share() {
    if (!made) return
    try {
      await navigator.share({ title: made.client.email, text: made.url })
    } catch {
      /* the person closed the sheet */
    }
  }

  if (made) {
    const until = made.client.expiryAt ? new Date(made.client.expiryAt).toLocaleDateString('ru-RU') : 'бессрочно'
    return (
      <div className="mx-auto max-w-md">
        <PageHeader title="Готово" />
        <Card className="grid gap-4 p-4">
          <div>
            <div className="text-lg font-semibold">{made.client.email}</div>
            <div className="mt-0.5 text-sm text-dim">
              {made.client.trial ? 'Пробная' : 'Платная'} · до {until} · {made.client.totalBytes ? `${Math.round(made.client.totalBytes / GB)} ГБ` : 'без лимита'}
            </div>
          </div>
          {made.warning && <Alert tone="warn">{made.warning}</Alert>}
          {made.url ? (
            <>
              <input
                readOnly
                value={made.url}
                onFocus={(e) => e.currentTarget.select()}
                aria-label="Ссылка подписки"
                className="h-11 w-full rounded-[10px] border border-line-strong bg-surface px-3 font-mono text-xs focus:border-brand focus:outline-none"
              />
              <div className="grid grid-cols-2 gap-2">
                <CopyButton text={made.url} variant="primary" className="h-11 justify-center" />
                {typeof navigator.share === 'function' ? <Button className="h-11" onClick={share}>Поделиться</Button> : <Button className="h-11" onClick={() => setQr(!qr)}>QR-код</Button>}
              </div>
              {typeof navigator.share === 'function' && (
                <button type="button" className="text-left text-sm text-dim underline-offset-2 hover:underline" onClick={() => setQr(!qr)}>{qr ? 'Скрыть QR-код' : 'Показать QR-код'}</button>
              )}
              {qr && <div className="ap-enter flex justify-center"><Qr text={made.url} /></div>}
            </>
          ) : (
            <Alert tone="warn">Задайте домен панели в «Настройках», чтобы получить ссылку подписки.</Alert>
          )}
          <Button className="h-11" onClick={again}><Icon name="plus" />Создать ещё</Button>
        </Card>
      </div>
    )
  }

  return (
    <div className="mx-auto max-w-md">
      <PageHeader title="Быстро создать" />
      <Card className="grid gap-5 p-4">
        <Segmented<Kind>
          label="Тип подписки"
          value={kind}
          onChange={pickKind}
          items={[
            { id: 'trial', label: 'Пробная' },
            { id: 'paid', label: 'Платная' },
          ]}
        />
        <Field label="Имя">
          <Input className="h-11" value={name} onChange={(e) => setName(e.target.value)} placeholder="Подберу сам" autoCapitalize="none" autoCorrect="off" spellCheck={false} />
        </Field>
        <div>
          <div className="mb-1.5 text-[13px] font-medium">Срок, дней</div>
          <div className="flex flex-wrap gap-2">
            {DAYS[kind].map((d) => (
              <button key={d} type="button" className={chip(!custom && days === d)} onClick={() => { setDays(d); setCustom('') }}>{d}</button>
            ))}
            <Input className="h-11 !w-24 text-center" inputMode="numeric" value={custom} onChange={(e) => setCustom(e.target.value.replace(/\D/g, ''))} placeholder="своё" aria-label="Свой срок в днях" />
          </div>
        </div>
        <div>
          <div className="mb-1.5 text-[13px] font-medium">Трафик</div>
          <div className="grid grid-cols-4 gap-2">
            {LIMITS.map((g) => (
              <button key={g} type="button" className={chip(limit === g)} onClick={() => setLimit(g)}>{g ? `${g} ГБ` : 'Безлимит'}</button>
            ))}
          </div>
        </div>
        {error && <Alert>{error}</Alert>}
        <Button variant="primary" className="h-12 text-base" onClick={create} disabled={busy || badDays}>{busy ? 'Создаём…' : 'Создать'}</Button>
      </Card>
    </div>
  )
}
