// useQuery: reads one path through the gateway as the current person, with
// optional polling and a whole read of a paged list.

import { useCallback, useEffect, useRef, useState } from 'react'
import type { Answer } from './api'
import { call, useSession } from './session'

export interface Query<T> {
  // answer is the latest answer for this path and person.
  answer: Answer<T> | null
  // data is the last successful answer's data, kept while a refresh runs or
  // after a refresh fails, so the screen does not empty itself.
  data: T | null
  loading: boolean
  // reload reads again; it settles once that read has landed or ended unanswered.
  reload: () => Promise<void>
}

interface Held<T> {
  key: string
  answer: Answer<T> | null
  data: T | null
  loading: boolean
}

// pageLimit bounds the pages one read of a whole list follows.
const pageLimit = 20

function isPaged(data: unknown): data is { items: unknown[]; next?: unknown } {
  return typeof data === 'object' && data !== null && 'items' in data && Array.isArray(data.items)
}

// cursorParam is next encoded for an address, or null for a cursor that
// cannot be (a lone surrogate makes encodeURIComponent throw URIError).
function cursorParam(next: string): string | null {
  try {
    return encodeURIComponent(next)
  } catch {
    return null
  }
}

// readAll reads a paged list whole: each answer's next cursor is followed
// with after=, and the pages' items joined, up to pageLimit pages. The answer
// keeps the cursor when pages remain, so the list can say it is not whole. A
// page that fails ends the read with its answer.
async function readAll<T>(path: string, signal: AbortSignal): Promise<Answer<T>> {
  const first = await call<T>({ method: 'GET', path, signal })
  if (first.kind !== 'ok') return first
  if (!isPaged(first.data)) {
    return { kind: 'failed', status: first.status, code: 'bad_answer', message: null, ref: first.ref, service: first.service }
  }
  const items: unknown[] = [...first.data.items]
  let next = typeof first.data.next === 'string' ? first.data.next : undefined
  for (let pages = 1; next && pages < pageLimit; pages++) {
    const after = cursorParam(next)
    if (after === null) return { kind: 'failed', status: first.status, code: 'bad_answer', message: null, ref: first.ref, service: first.service }
    const page = await call<T>({ method: 'GET', path: `${path}${path.includes('?') ? '&' : '?'}after=${after}`, signal })
    if (page.kind !== 'ok') return page
    if (!isPaged(page.data)) {
      return { kind: 'failed', status: page.status, code: 'bad_answer', message: null, ref: page.ref, service: page.service }
    }
    items.push(...page.data.items)
    next = typeof page.data.next === 'string' ? page.data.next : undefined
  }
  return { ...first, data: { ...first.data, items, next } as T }
}

// useQuery reads one path through the gateway as the current person. A
// change of person starts again from nothing. With poll, it reads again every
// poll milliseconds while the tab is visible, never two at once, until the
// service answers 404. With all, a paged list is read whole (readAll).
export function useQuery<T>(path: string | null, options: { poll?: number; all?: boolean; stopWhen?: (data: T) => boolean } = {}): Query<T> {
  const { generation } = useSession()
  const key = `${generation}|${path ?? ''}`
  const [held, setHeld] = useState<Held<T>>({ key, answer: null, data: null, loading: !!path })
  const [round, setRound] = useState(0)
  const poll = options.poll
  const all = options.all ?? false
  const stopWhenRef = useRef(options.stopWhen)
  stopWhenRef.current = options.stopWhen
  // owed holds the reloads asked for since the effect last started.
  const owed = useRef<(() => void)[]>([])

  useEffect(() => {
    // The reloads owed now are answered by this effect's first read.
    const waiting = owed.current.splice(0)
    const settle = () => {
      for (const done of waiting.splice(0)) done()
    }
    if (!path) {
      settle()
      return
    }
    const controller = new AbortController()
    let busy = false
    let timer: ReturnType<typeof setInterval> | undefined
    const load = () => {
      if (busy) return
      busy = true
      setHeld((h) => (h.key === key ? { ...h, loading: true } : { key, answer: null, data: null, loading: true }))
      const read = all ? readAll<T>(path, controller.signal) : call<T>({ method: 'GET', path, signal: controller.signal })
      void read.then((answer) => {
        busy = false
        if (answer.kind === 'cancelled') {
          settle()
          return
        }
        // A service that says the thing does not exist leaves nothing to
        // follow, and the page keeps showing one Ref. The gateway's own 404
        // (no route under the policy in force) can pass, so it is asked again.
        if (answer.kind === 'refused' && answer.status === 404 && answer.service) clearInterval(timer)
        if (answer.kind === 'ok' && stopWhenRef.current?.(answer.data)) clearInterval(timer)
        setHeld((h) => ({
          key,
          answer,
          data: answer.kind === 'ok' ? answer.data : h.key === key ? h.data : null,
          loading: false,
        }))
        settle()
      })
    }
    load()
    timer = poll
      ? setInterval(() => {
          if (document.visibilityState === 'visible') load()
        }, poll)
      : undefined
    return () => {
      controller.abort()
      clearInterval(timer)
      settle()
    }
  }, [key, path, poll, all, round])

  const reload = useCallback(
    () =>
      new Promise<void>((done) => {
        owed.current.push(done)
        setRound((r) => r + 1)
      }),
    [],
  )
  if (held.key !== key) return { answer: null, data: null, loading: !!path, reload }
  return { answer: held.answer, data: held.data, loading: held.loading, reload }
}
