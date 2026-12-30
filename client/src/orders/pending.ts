// The checkout attempt this tab sent without a definite answer, held in the
// tab's sessionStorage. Leaving checkout or loading the page again keeps its
// idempotency key and frozen body, so only "Send the same order again" sends
// it, and the Orders service applies one key once for a day. A definite answer, "Change
// the order instead" or a change of person ends it.

import { useSyncExternalStore } from 'react'
import { isIdempotencyKey } from '../lib/api'
import { describe, type Problem, type Write } from '../lib/messages'
import { lapsedAtLoad, onIdentityChange } from '../lib/session'
import type { Basket } from '../lib/basket'
import { payments, type Address, type Payment } from '../lib/types'

export interface Attempt {
  key: string
  sentAt: number // of the first send, in Unix milliseconds
  body: { merchant: string; items: { item: string; quantity: number }[]; address: Address; note: string; payment: Payment; total_sen: number }
}

// Orders keeps a checkout's key for at least 24 hours. An hour of them is left for a slow resend.
const keyLife = 23 * 60 * 60 * 1000

// expired reports whether Orders may have forgotten attempt's key, so that a resend could place a second order.
export const expired = (attempt: Attempt): boolean => Date.now() - attempt.sentAt >= keyLife

// sending: sent and not answered yet, with the earlier unknown outcome when it
// is a resend; unknown: the answer was lost or did not say what happened.
export type Pending =
  | { state: 'sending'; attempt: Attempt; problem: Problem | null }
  | { state: 'unknown'; attempt: Attempt; problem: Problem }

// How checkout words an unknown outcome.
export const orderWrite: Write = { object: 'your order', done: 'placed', check: 'Check My orders' }

const storageKey = 'fetch.checkout'

const isObject = (value: unknown): value is object => typeof value === 'object' && value !== null
const field = (value: object, name: string): unknown => Reflect.get(value, name)
const isText = (value: unknown): value is string => typeof value === 'string'
const isNullableText = (value: unknown): value is string | null => value === null || isText(value)

const orderId = /^ORD-\d+$/

// placedId is the ID of the order in a checkout's answer, or null when it names none.
export function placedId(answer: unknown): string | null {
  const order = isObject(answer) ? field(answer, 'order') : null
  const id = isObject(order) ? field(order, 'id') : null
  return isText(id) && orderId.test(id) ? id : null
}

function isLine(value: unknown): boolean {
  return isObject(value) && isText(field(value, 'item')) && Number.isInteger(field(value, 'quantity'))
}

function isAddress(value: unknown): value is Address {
  return isObject(value) && ['line1', 'line2', 'postcode', 'city', 'state'].every((name) => isText(field(value, name)))
}

function isAttempt(value: unknown): value is Attempt {
  if (!isObject(value)) return false
  const key = field(value, 'key')
  const body = field(value, 'body')
  if (!isText(key) || !isIdempotencyKey(key) || !Number.isSafeInteger(field(value, 'sentAt')) || !isObject(body)) return false
  const items = field(body, 'items')
  const payment = field(body, 'payment')
  return isText(field(body, 'merchant')) && isText(field(body, 'note')) && payments.some((known) => known === payment) &&
    Number.isSafeInteger(field(body, 'total_sen')) && Array.isArray(items) && items.every(isLine) && isAddress(field(body, 'address'))
}

function isProblem(value: unknown): value is Problem {
  if (!isObject(value)) return false
  const status = field(value, 'status')
  return isText(field(value, 'title')) && ['detail', 'by', 'ref', 'code'].every((name) => isNullableText(field(value, name))) &&
    (status === null || Number.isInteger(status)) && typeof field(value, 'unknown') === 'boolean'
}

// stored is the parsed stored value: null when there is none, storage is
// refused or the text is not JSON.
function stored(): unknown {
  try {
    const raw = sessionStorage.getItem(storageKey)
    return raw ? JSON.parse(raw) : null
  } catch {
    return null
  }
}

// read restores the stored attempt. One stored while it was being sent lost
// its answer with the page that sent it, so it is an unknown outcome now.
function read(): Pending | null {
  const value = stored()
  if (!isObject(value)) return null
  const attempt = field(value, 'attempt')
  const problem = field(value, 'problem')
  if (!isAttempt(attempt) || (problem !== null && !isProblem(problem))) return null
  const lost = problem ?? describe({ kind: 'no-answer', reason: 'network' }, orderWrite)
  return lost ? { state: 'unknown', attempt, problem: lost } : null
}

// Read after the checks above exist: they are constants, not hoisted.
let pending: Pending | null = read()
const listeners = new Set<() => void>()

function save(next: Pending | null) {
  pending = next
  try {
    if (next) sessionStorage.setItem(storageKey, JSON.stringify(next))
    else sessionStorage.removeItem(storageKey)
  } catch {
    // Storage refused: the attempt lasts for this page only.
  }
  for (const listener of listeners) listener()
}

// An attempt belongs to the person who sent it, as the basket does.
onIdentityChange((hadSession) => {
  if (hadSession) save(null)
})
if (lapsedAtLoad()) save(null)

// start records that attempt is being sent, keeping an earlier unknown outcome.
export function start(attempt: Attempt) {
  save({ state: 'sending', attempt, problem: pending?.attempt.key === attempt.key ? pending.problem : null })
}

// lost records that attempt's outcome is unknown. An answer for an attempt that
// has since ended (another person, or the order changed) changes nothing.
export function lost(attempt: Attempt, problem: Problem) {
  if (pending?.attempt.key === attempt.key) save({ state: 'unknown', attempt, problem })
}

// settle ends attempt: it was answered definitely, or the person changed it.
export function settle(attempt: Attempt) {
  if (pending?.attempt.key === attempt.key) save(null)
}

// sameOrder reports whether attempt is for what basket holds now; a changed
// basket is a changed order, as "Change the order instead" is.
export function sameOrder(attempt: Attempt, basket: Basket | null): boolean {
  const { merchant, items } = attempt.body
  return !!basket && basket.merchant.id === merchant && basket.lines.length === items.length &&
    basket.lines.every((line, index) => line.item === items[index].item && line.quantity === items[index].quantity)
}

function subscribe(listener: () => void) {
  listeners.add(listener)
  return () => listeners.delete(listener)
}

export function usePending(): Pending | null {
  return useSyncExternalStore(subscribe, () => pending)
}
