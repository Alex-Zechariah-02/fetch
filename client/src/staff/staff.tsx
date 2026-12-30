// Shared pieces of the partner workspaces: titles, view tabs, one write at a
// time with its outcome, order cards and board columns.
import { useEffect, useRef, useState, type ReactNode } from 'react'
import { outcomeOfWrite, type Answer } from '../lib/api'
import { rm, time, reference } from '../lib/format'
import { describe, type Problem, type Write } from '../lib/messages'
import { Link } from '../lib/router'
import { call } from '../lib/session'
import type { Job, Order } from '../lib/types'
import { OrderBadge } from '../ui/badge'
import { cx } from '../ui/cx'
import { ProblemNotice } from '../ui/notice'

export function WorkspaceTitle({ title, subtitle, children }: { title: string; subtitle?: ReactNode; children?: ReactNode }) {
  return (
    <div className="mt-8 flex flex-wrap items-end justify-between gap-4">
      <div>
        <h1 className="text-[34px] leading-none font-extrabold tracking-[-0.035em]">{title}</h1>
        {subtitle && <p className="mt-2 text-ink-2">{subtitle}</p>}
      </div>
      {children}
    </div>
  )
}

// Tabs switch between views of a workspace. Each view has its own address,
// so they are links marked with aria-current, not ARIA tabs.
export function Tabs<T extends string>({ tabs, current, href }: { tabs: readonly { id: T; label: string }[]; current: T; href: (id: T) => string }) {
  return (
    <nav aria-label="Views" className="mt-6">
      <ul className="inline-flex max-w-full flex-wrap rounded-xl bg-sunken p-1 ring-1 ring-line">
        {tabs.map((tab) => (
          <li key={tab.id}>
            <Link to={href(tab.id)} replace aria-current={current === tab.id ? 'page' : undefined} className={cx('block rounded-lg px-4 py-2 text-sm font-semibold', current === tab.id ? 'bg-surface text-ink shadow-card' : 'text-ink-2 hover:text-ink')}>
              {tab.label}
            </Link>
          </li>
        ))}
      </ul>
    </nav>
  )
}

export interface ActionCommand {
  method: 'POST' | 'PATCH'
  path: string
  body?: unknown
}

type ActionState =
  | { kind: 'idle' }
  | { kind: 'running'; key: string }
  | { kind: 'done'; key: string }
  | { kind: 'problem'; key: string; problem: Problem }

// useAction runs one write at a time across every card that shares it and
// describes its outcome; blocked(key) tells the other cards to disable their
// buttons meanwhile. A write ends once onDone has brought its result onto the
// page, so no button acts on data from before it.
export function useAction<T = unknown>(onDone: (answer: Answer<T>) => Promise<unknown>) {
  const [state, setState] = useState<ActionState>({ kind: 'idle' })
  // running guards against a second click before React paints the running state.
  const running = useRef(false)
  const mounted = useRef(true)
  const doneTimer = useRef<ReturnType<typeof setTimeout>>(undefined)
  useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
      clearTimeout(doneTimer.current)
    }
  }, [])
  const busy = state.kind === 'running' ? state.key : null
  const blocked = (key: string) => busy !== null && busy !== key
  const run = async (key: string, command: ActionCommand, write: Write) => {
    if (running.current || !mounted.current) return
    running.current = true
    clearTimeout(doneTimer.current)
    setState({ kind: 'running', key })
    const answer = await call<T>(command)
    if (answer.kind !== 'cancelled') await onDone(answer)
    running.current = false
    if (!mounted.current) return
    if (answer.kind === 'cancelled') {
      setState({ kind: 'idle' })
      return
    }
    if (outcomeOfWrite(answer) === 'done') {
      setState({ kind: 'done', key })
      // "Saved" stays long enough to notice, then clears so the row looks settled.
      doneTimer.current = setTimeout(() => {
        if (mounted.current) setState((current) => (current.kind === 'done' && current.key === key ? { kind: 'idle' } : current))
      }, 2400)
    } else {
      const described = describe(answer, write)
      setState(described ? { kind: 'problem', key, problem: described } : { kind: 'idle' })
    }
  }
  const problem = state.kind === 'problem' ? { key: state.key, problem: state.problem } : null
  const done = state.kind === 'done' ? state.key : null
  return { busy, blocked, problem, done, run }
}

// OrderCard shows one order as the person looking at it needs it: a shop
// sees what to cook, a rider sees where to collect, where to deliver and any
// cash to collect, support sees both ends.
export function OrderCard({ order, action, problem, view, wide = false }: { order: Order | Job; action?: ReactNode; problem?: Problem | null; view: 'shop' | 'rider' | 'support'; wide?: boolean }) {
  const count = order.items.reduce((sum, line) => sum + line.quantity, 0)
  const customer = 'customer' in order ? order : null
  const street = customer && `${customer.address.line1}${customer.address.line2 ? `, ${customer.address.line2}` : ''}, `
  const address = `${street ?? ''}${order.address.postcode} ${order.address.city}`
  return (
    <article className={cx('flex flex-col gap-3 rounded-2xl bg-surface p-4 shadow-card', wide && 'sm:flex-row sm:items-start')} aria-label={`Order ${reference(order.id)}`}>
      <div className="min-w-0 flex-1">
        <div className="flex flex-wrap items-center gap-2">
          <span className="font-extrabold tracking-[-0.01em]">Order {reference(order.id)}</span>
          <OrderBadge status={order.status} />
          <span className="text-xs text-ink-3 tabular-nums">{time(order.created_at)}</span>
        </div>
        {view === 'rider' ? (
          <dl className="mt-2 grid grid-cols-[auto_1fr] gap-x-3 gap-y-1 text-sm">
            <dt className="text-ink-3">Collect from</dt><dd className="font-semibold">{order.merchant_name}</dd>
            <dt className="text-ink-3">Deliver to</dt><dd>{address}</dd>
            <dt className="text-ink-3">Payment</dt>
            <dd className={order.payment === 'cash' ? 'font-bold text-ink' : 'text-ink-2'}>{order.payment === 'cash' ? `Collect ${rm(order.total_sen)} in cash` : 'Already paid by wallet'}</dd>
          </dl>
        ) : (
          <>
            {view === 'support' && customer && <p className="mt-1 text-sm text-ink-2">{order.merchant_name} → {customer.customer}</p>}
            <ul className="mt-2 flex flex-col gap-0.5 text-sm">
              {order.items.map((line) => <li key={line.item}><span className="font-bold tabular-nums">{line.quantity} ×</span> {line.name}</li>)}
            </ul>
          </>
        )}
        {customer?.note && <p className="mt-2 rounded-lg bg-warn-soft px-2.5 py-1.5 text-sm text-ink">Note: {customer.note}</p>}
        <p className="mt-2 text-xs text-ink-3">
          {count === 1 ? '1 item' : `${count} items`}{view !== 'rider' && ` · ${rm(order.total_sen)} · ${order.payment === 'cash' ? 'cash on delivery' : 'paid by wallet'}`}
        </p>
        {view === 'support' && <p className="mt-0.5 text-xs text-ink-3">{address}</p>}
      </div>
      {(action || problem) && (
        <div className={cx('flex flex-col gap-2', wide && 'sm:w-64')}>
          {action}
          {problem && <ProblemNotice problem={problem} />}
        </div>
      )}
    </article>
  )
}

export function Column({ title, hint, count, children }: { title: string; hint: string; count: number; children: ReactNode }) {
  return (
    <section aria-label={title} className="flex min-w-0 flex-col gap-3 rounded-3xl bg-sunken p-3">
      <div className="px-2 pt-1">
        <h2 className="flex items-center gap-2 font-extrabold">{title}<span className="rounded-full bg-surface px-2 text-sm text-ink-2 tabular-nums">{count}</span></h2>
        <p className="text-xs text-ink-3">{hint}</p>
      </div>
      {children}
    </section>
  )
}
