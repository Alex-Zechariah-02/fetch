// The delivery address for this tab, chosen in the header or at checkout and
// held in this tab's sessionStorage. It belongs to one person: a change of
// person clears it.

import { useSyncExternalStore } from 'react'
import { lapsedAtLoad, onIdentityChange } from './session'
import { states, type Address } from './types'

// Counted in Unicode code points, as the Orders service counts them.
export const addressLimits = { line1: 100, line2: 100, postcode: 5, city: 40 } as const

// Prefilled with Kuala Lumpur, where the shops are; any town or state may replace it.
export const blankAddress: Address = { line1: '', line2: '', postcode: '', city: 'Kuala Lumpur', state: 'Wilayah Persekutuan Kuala Lumpur' }
export const defaultAddress: Address = { line1: '1 Jalan Ampang', line2: 'Level 10', postcode: '50450', city: 'Kuala Lumpur', state: 'Wilayah Persekutuan Kuala Lumpur' }

export function cleanPostcode(raw: string): string {
  return raw.replace(/\D/g, '').slice(0, addressLimits.postcode)
}

export function trimAddress(a: Address): Address {
  return { ...a, line1: a.line1.trim(), line2: a.line2.trim(), city: a.city.trim() }
}

function isState(value: string): boolean {
  return (states as readonly string[]).includes(value)
}

const storageKey = 'fetch.address'
const listeners = new Set<() => void>()
let address: Address | null = read()

function read(): Address | null {
  try {
    const raw = sessionStorage.getItem(storageKey)
    const value = raw ? (JSON.parse(raw) as Address) : null
    if (!value || !(['line1', 'line2', 'postcode', 'city', 'state'] as const).every((field) => typeof value[field] === 'string')) return null
    if (Object.keys(addressErrors(value)).length) return null
    return value
  } catch {
    return null
  }
}

export function setAddress(next: Address | null) {
  address = next
  try {
    if (next) sessionStorage.setItem(storageKey, JSON.stringify(next))
    else sessionStorage.removeItem(storageKey)
  } catch {
    // Storage refused: the address lasts for this page only.
  }
  for (const listener of listeners) listener()
}

// As the basket: kept when a visitor signs in, cleared for anyone else.
onIdentityChange((hadSession) => {
  if (hadSession) setAddress(null)
})
// A session that lapsed before this page loaded was a person too.
if (lapsedAtLoad()) setAddress(null)

// savedAddress is the address saved now, for code that runs outside a render.
export function savedAddress(): Address | null {
  return address
}

export function useAddress(): Address | null {
  return useSyncExternalStore(
    (listener) => {
      listeners.add(listener)
      return () => listeners.delete(listener)
    },
    () => address,
  )
}

// Address checks matching the gateway's order schema, so a person sees the
// problem before sending. The gateway still validates.
export function addressErrors(a: Address): Partial<Record<keyof Address, string>> {
  const errors: Partial<Record<keyof Address, string>> = {}
  if (!a.line1.trim()) errors.line1 = 'Enter the street address.'
  else if ([...a.line1].length > addressLimits.line1) errors.line1 = `Use ${addressLimits.line1} characters or fewer.`
  if ([...a.line2].length > addressLimits.line2) errors.line2 = `Use ${addressLimits.line2} characters or fewer.`
  if (!/^\d{5}$/.test(a.postcode)) errors.postcode = `Enter the ${addressLimits.postcode}-digit postcode.`
  if (!a.city.trim()) errors.city = 'Enter the town or city.'
  else if ([...a.city].length > addressLimits.city) errors.city = `Use ${addressLimits.city} characters or fewer.`
  if (!isState(a.state)) errors.state = 'Choose the state.'
  return errors
}
