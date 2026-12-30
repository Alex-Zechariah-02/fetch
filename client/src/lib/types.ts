// Shapes of the answers of the Inventory, Orders, Reports, Support and Fetch
// Accounts APIs.

// Each list below holds every value the services send for its field, and its
// type follows the list, so a page that handles one value less does not build.
export const sections = ['food', 'mart'] as const
export type Section = (typeof sections)[number]
export const roles = ['CUSTOMER', 'MERCHANT', 'RIDER', 'SUPPORT', 'OPERATIONS'] as const
export type Role = (typeof roles)[number]
// homes are the app's own home pages.
export const homes = ['/', '/merchant', '/rider', '/support', '/ops'] as const
export type StockState = 'in_stock' | 'low' | 'out' | 'made_to_order'
export const orderStatuses = ['placed', 'accepted', 'ready', 'picked_up', 'delivered', 'cancelled'] as const
export type OrderStatus = (typeof orderStatuses)[number]
// endedStatuses are the statuses no order leaves.
export const endedStatuses: readonly OrderStatus[] = ['delivered', 'cancelled']
export const payments = ['cash', 'wallet'] as const
export type Payment = (typeof payments)[number]
export const ticketStatuses = ['open', 'answered', 'resolved'] as const
export type TicketStatus = (typeof ticketStatuses)[number]
// freeReasons are the reasons a quote gives for a free delivery.
export const freeReasons = ['first_mart_order'] as const
export type FreeReason = (typeof freeReasons)[number]

export interface Category { id: string; name: string; section: Section }

export interface Merchant {
  id: string
  name: string
  section: Section
  category: string
  area: string
  delivery_minutes: { min: number; max: number }
  delivery_fee_sen: number
  open: boolean
}

export interface Item {
  id: string
  merchant: string
  name: string
  description: string
  group: string
  price_sen: number
  available: boolean
  stock_state: StockState
}

export interface List<T> { items: T[]; next?: string }
export interface MerchantPage { merchant: Merchant; menu: { group: string; items: Item[] }[] }
export interface ItemPage { item: Item; merchant: Merchant }
export interface SearchHit { merchant: Merchant; item: Item }
export interface Stock { item: string; stock: number; reserved: number }

export interface Address { line1: string; line2: string; postcode: string; city: string; state: string }
export interface Area { postcode: string; city: string }

export interface Order {
  id: string
  customer: string
  merchant: string
  merchant_name: string
  items: { item: string; name: string; quantity: number; unit_price_sen: number }[]
  subtotal_sen: number
  delivery_fee_sen: number
  total_sen: number
  payment: Payment
  address: Address
  note: string
  status: OrderStatus
  rider: string | null
  timeline: { status: OrderStatus; at: string }[]
  created_at: string
}

export interface Quote { merchant: string; delivery_fee_sen: number; free_delivery: boolean; reason: string | null }
// Job is an order that waits for a rider: the area, and nothing about the customer.
export interface Job {
  id: string
  merchant: string
  merchant_name: string
  items: { item: string; name: string; quantity: number; unit_price_sen: number }[]
  subtotal_sen: number
  delivery_fee_sen: number
  total_sen: number
  payment: Payment
  address: Area
  status: OrderStatus
  rider: string | null
  timeline: { status: OrderStatus; at: string }[]
  created_at: string
}

export interface Jobs { available: Job[]; mine: Order[]; next?: string }

export interface Ticket {
  id: string
  customer: string
  customer_name: string
  order: string | null
  request_ref: string | null
  subject: string
  status: TicketStatus
  messages: { from: 'customer' | 'agent'; author: string; author_name: string; body: string; at: string }[]
  created_at: string
}

// TicketSummary is a ticket in a list: no messages, a preview of the last one.
export interface TicketSummary {
  id: string
  customer: string
  customer_name: string
  order: string | null
  request_ref: string | null
  subject: string
  status: TicketStatus
  message_count: number
  preview: string
  updated_at: string
  created_at: string
}

export interface User {
  id: string
  name: string
  email: string
  roles: Role[]
  merchant: string | null
  home: (typeof homes)[number]
}

export interface SignedIn { token: string; expires_at: string; user: User }

export interface MerchantReport {
  merchant: string
  from: string
  to: string
  orders: number
  revenue_sen: number
  by_day: { date: string; orders: number; revenue_sen: number }[]
}
export interface Summary { from: string; to: string; orders: number; revenue_sen: number; customers: number; merchants: number; average_order_sen: number }
export interface Sales { months: { month: string; section: Section; orders: number; revenue_sen: number }[] }
export interface TopItems { items: { item: string; name: string; merchant: string; quantity: number; revenue_sen: number }[] }

// The states the gateway's order schema accepts for an address.
export const states = [
  'Johor', 'Kedah', 'Kelantan', 'Melaka', 'Negeri Sembilan', 'Pahang', 'Perak', 'Perlis', 'Pulau Pinang',
  'Sabah', 'Sarawak', 'Selangor', 'Terengganu', 'Wilayah Persekutuan Kuala Lumpur',
  'Wilayah Persekutuan Labuan', 'Wilayah Persekutuan Putrajaya',
] as const
