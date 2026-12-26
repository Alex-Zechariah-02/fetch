// useQuery: reads one path through the gateway as the current person, with
// optional polling and a whole read of a paged list.

import { useCallback, useEffect, useEffectEvent, useRef, useState } from 'react'
import type { Answer } from './api'
import { call, useSession } from './session'

export interface Query<T> {
  // answer is the latest answer for this path and person.
  answer: Answer<T> | null
  // data is the last successful answer's data, kept while a refresh runs or
  // after a refresh fails, so the screen does not empty itself.
  data: T | null
  // began is when the read that gave data began, on performance.now's clock.
  began: number
  loading: boolean
  // reload reads again; it settles once that read has landed or ended unanswered.
  reload: () => Promise<void>
}

interface Held<T> {
  key: string
  answer: Answer<T> | null
  data: T | null
  began: number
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
// page that fails ends the read with its answer. onPage is told of each page asked for.
async function readAll<T>(path: string, signal: AbortSignal, onPage: () => void): Promise<Answer<T>> {
  onPage()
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
    onPage()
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

// readLists reads each of paths whole, one after the other, and joins their
// items. A list that fails ends the read with its answer.
async function readLists<T>(paths: readonly string[], signal: AbortSignal, onPage: () => void): Promise<Answer<T>> {
  const [path, ...rest] = paths
  const first = await readAll<T>(path, signal, onPage)
  if (first.kind !== 'ok' || !rest.length) return first
  const others = await readLists<T>(rest, signal, onPage)
  if (others.kind !== 'ok' || !isPaged(first.data) || !isPaged(others.data)) return others
  return { ...first, data: { ...first.data, items: [...first.data.items, ...others.data.items], next: first.data.next ?? others.data.next } as T }
}

// useQuery reads path through the gateway as the current person. A
// change of person starts again from nothing. With poll, it reads again every
// poll milliseconds while the tab is visible, never two at once, until the
// service answers 404. With all, a paged list is read whole (readAll), and
// several paths, a constant array, are read as one list (readLists). A read of n
// pages for each path takes n turns of the poll, so a long list asks no more
// often than a short one and stays inside the gateway's rate limit.
export function useQuery<T>(path: string | readonly string[] | null, options: { poll?: number; all?: boolean; stopWhen?: (data: T) => boolean } = {}): Query<T> {
  const { generation } = useSession()
  const key = `${generation}|${String(path ?? '')}`
  const [held, setHeld] = useState<Held<T>>({ key, answer: null, data: null, began: 0, loading: !!path })
  const [round, setRound] = useState(0)
  const poll = options.poll
  const all = options.all ?? false
  const stopWhen = useEffectEvent((data: T) => options.stopWhen?.(data) ?? false)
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
    const paths = typeof path === 'string' ? [path] : path
    const controller = new AbortController()
    let busy = false
    let timer: ReturnType<typeof setInterval> | undefined
    // pages counts the last read's pages; turns is how many polls it still covers.
    let pages = 0
    let turns = 0
    const load = () => {
      if (busy) return
      busy = true
      pages = 0
      const began = performance.now()
      setHeld((h) => (h.key === key ? { ...h, loading: true } : { key, answer: null, data: null, began: 0, loading: true }))
      const read = all ? readLists<T>(paths, controller.signal, () => { pages++ }) : call<T>({ method: 'GET', path: paths[0], signal: controller.signal })
      void read.then((answer) => {
        busy = false
        turns = Math.ceil(pages / paths.length) - 1
        if (answer.kind === 'cancelled') {
          settle()
          return
        }
        // A service that says the thing does not exist leaves nothing to
        // follow, and the page keeps showing one Ref. The gateway's own 404
        // (no route under the policy in force) can pass, so it is asked again.
        if (answer.kind === 'refused' && answer.status === 404 && answer.service) clearInterval(timer)
        if (answer.kind === 'ok' && stopWhen(answer.data)) clearInterval(timer)
        setHeld((h) => ({
          key,
          answer,
          data: answer.kind === 'ok' ? answer.data : h.key === key ? h.data : null,
          began: answer.kind === 'ok' ? began : h.began,
          loading: false,
        }))
        settle()
      })
    }
    load()
    timer = poll
      ? setInterval(() => {
          if (turns > 0) turns--
          else if (document.visibilityState === 'visible') load()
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
  if (held.key !== key) return { answer: null, data: null, began: 0, loading: !!path, reload }
  return { answer: held.answer, data: held.data, began: held.began, loading: held.loading, reload }
}
