// Shop formatting: money in ringgit, times and days in Malaysian time, order
// references, status, payment and free-delivery wording, and counts.

import { freeReasons, type FreeReason, type Merchant, type OrderStatus, type Payment, type Quote } from './types'

// Money is an integer number of sen; Malaysia writes it as "RM 12.90".
export function rm(sen: number): string {
  const sign = sen < 0 ? '−' : ''
  const value = Math.abs(sen)
  return `${sign}RM ${Math.floor(value / 100).toLocaleString('en-MY')}.${String(value % 100).padStart(2, '0')}`
}

export function minutes(merchant: Merchant): string {
  return `${merchant.delivery_minutes.min}–${merchant.delivery_minutes.max} min`
}

const timeFormat = new Intl.DateTimeFormat('en-MY', { hour: 'numeric', minute: '2-digit', timeZone: 'Asia/Kuala_Lumpur' })
const dateFormat = new Intl.DateTimeFormat('en-MY', { day: 'numeric', month: 'short', timeZone: 'Asia/Kuala_Lumpur' })
const dayFormat = new Intl.DateTimeFormat('en-MY', { day: 'numeric', month: 'short', year: 'numeric', timeZone: 'Asia/Kuala_Lumpur' })

// Times are shown in Malaysian time, regardless of the computer's time zone.
export function time(iso: string): string {
  return timeFormat.format(new Date(iso))
}

// when shows a time on its Malaysian calendar day; "Today" only for the
// same day of the same year.
export function when(iso: string): string {
  const date = new Date(iso)
  const today = dayFormat.format(date) === dayFormat.format(new Date())
  return `${today ? 'Today' : dateFormat.format(date)}, ${timeFormat.format(date)}`
}

// reference shows an order or ticket ID the way people quote it, as a short
// number: ORD-1001 reads #1001. The full ID stays in links and requests.
export function reference(id: string): string {
  return `#${id.replace(/^[A-Z]+-/, '')}`
}

export function day(isoDate: string): string {
  return dayFormat.format(new Date(isoDate))
}

export const statusNames: Record<OrderStatus, string> = {
  placed: 'Placed',
  accepted: 'Being prepared',
  ready: 'Ready for pickup',
  picked_up: 'On the way',
  delivered: 'Delivered',
  cancelled: 'Cancelled',
}

export const paymentNames: Record<Payment, string> = {
  cash: 'Cash on delivery',
  wallet: 'Fetch wallet',
}

// freeTexts say why a delivery is free: a sentence for a price line and a
// phrase for a shop's header.
const freeTexts: Record<FreeReason, { sentence: string; phrase: string }> = {
  first_mart_order: { sentence: 'Free because this is your first Fetch Mart order.', phrase: 'your first Mart order' },
}

// freeText returns the wording of a free delivery's reason, or null when the
// delivery has a fee or the reason is one the app does not know.
export function freeText(quote: Quote | null): { sentence: string; phrase: string } | null {
  if (!quote?.free_delivery) return null
  const reason = freeReasons.find((known) => known === quote.reason)
  return reason ? freeTexts[reason] : null
}

export function plural(count: number, one: string, many = `${one}s`): string {
  return `${count.toLocaleString('en-MY')} ${count === 1 ? one : many}`
}
