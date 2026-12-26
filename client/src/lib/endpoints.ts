// Typed Fetch API paths, shared polling cadences, contract bounds and query hooks.

import type { Answer } from './api'
import { useQuery, type Query } from './query'
import { call } from './session'
import type { List, Order, OrderStatus, Ticket, TicketStatus, TicketSummary, User } from './types'

export const orderPollMs = 5_000
export const supportPollMs = { list: 20_000, queue: 10_000, ticket: 10_000 } as const

// signinLimits are the longest email address and password that Fetch Accounts accepts.
export const signinLimits = { emailMax: 254, passwordMax: 256 } as const
export const supportLimits = { subjectMin: 5, subjectMax: 120, messageMax: 2000, refMin: 16, refMax: 64 } as const
// searchLimits bound a search in characters, counted as Unicode code points.
export const searchLimits = { searchMin: 2, searchMax: 40 } as const
export const inventoryLimits = { minPriceSen: 50, maxPriceSen: 100_000, maxStockDelta: 100 } as const

export const orderPath = {
  detail: (id: string) => `/orders/detail/${encodeURIComponent(id)}`,
  cancel: (id: string) => `/orders/cancel/${encodeURIComponent(id)}`,
  accept: (id: string) => `/orders/accept/${encodeURIComponent(id)}`,
  ready: (id: string) => `/orders/ready/${encodeURIComponent(id)}`,
  pickup: (id: string) => `/orders/pickup/${encodeURIComponent(id)}`,
  deliver: (id: string) => `/orders/deliver/${encodeURIComponent(id)}`,
  // The orders a shop still works on, in the order that they move.
  board: (['placed', 'accepted', 'ready'] satisfies OrderStatus[]).map((status) => `/orders/merchant?status=${status}&limit=100`),
  jobs: '/orders/jobs',
  wallet: '/orders/wallet',
} as const

export const supportPath = {
  mine: '/support/mine',
  tickets: '/support/tickets',
  queue: (status: TicketStatus | 'all') => `/support/queue${status === 'all' ? '' : `?status=${status}`}`,
  ticket: (id: string) => `/support/ticket/${encodeURIComponent(id)}`,
  reply: (id: string) => `/support/reply/${encodeURIComponent(id)}`,
  resolve: (id: string) => `/support/resolve/${encodeURIComponent(id)}`,
} as const

export const inventoryPath = {
  merchant: (id: string) => `/inventory/merchants/${encodeURIComponent(id)}`,
  item: (id: string) => `/inventory/items/${encodeURIComponent(id)}`,
  stock: (id: string) => `/inventory/stock/${encodeURIComponent(id)}`,
} as const

export function useAccountMe(): Query<{ user: User }> {
  return useQuery<{ user: User }>('/accounts/me')
}

export function useWallet(): Query<{ balance_sen: number }> {
  return useQuery<{ balance_sen: number }>(orderPath.wallet)
}

export function useOrderDetail(id: string | null, options?: { poll?: number; stopWhen?: (data: { order: Order }) => boolean }): Query<{ order: Order }> {
  return useQuery<{ order: Order }>(id ? orderPath.detail(id) : null, options)
}

export function useMyTickets(): Query<List<TicketSummary>> {
  return useQuery<List<TicketSummary>>(supportPath.mine, { poll: supportPollMs.list, all: true })
}

export function useSupportQueue(status: TicketStatus | 'all'): Query<List<TicketSummary>> {
  return useQuery<List<TicketSummary>>(supportPath.queue(status), { poll: supportPollMs.queue, all: true })
}

export function useTicket(id: string): Query<{ ticket: Ticket }> {
  // A resolved ticket is final, so its page stops asking.
  return useQuery<{ ticket: Ticket }>(supportPath.ticket(id), { poll: supportPollMs.ticket, stopWhen: (data) => data.ticket.status === 'resolved' })
}

export function createTicket(body: { subject: string; message: string; order?: string; request_ref?: string }): Promise<Answer<{ ticket: Ticket }>> {
  return call<{ ticket: Ticket }>({ method: 'POST', path: supportPath.tickets, body })
}

export function replyTicket(id: string, message: string): Promise<Answer<{ ticket: Ticket }>> {
  return call<{ ticket: Ticket }>({ method: 'POST', path: supportPath.reply(id), body: { message } })
}

// parseDelta reads a typed stock change, or null when it is not a whole number,
// is zero or is more than Inventory changes at once.
export function parseDelta(text: string): number | null {
  if (!/^[+-]?\d{1,3}$/.test(text)) return null
  const units = Number(text)
  return units !== 0 && Math.abs(units) <= inventoryLimits.maxStockDelta ? units : null
}

// parsePrice reads a menu price typed in ringgit as whole sen, or null when it
// is no such amount or outside the prices Inventory takes.
export function parsePrice(text: string): number | null {
  const match = /^(\d{1,4})(?:\.(\d{1,2}))?$/.exec(text)
  if (!match) return null
  const sen = Number(match[1]) * 100 + Number((match[2] ?? '').padEnd(2, '0'))
  return sen >= inventoryLimits.minPriceSen && sen <= inventoryLimits.maxPriceSen ? sen : null
}
