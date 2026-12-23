// The shared values of EAT_PORT_OFFSET, for a test of each TypeScript reader of
// the setting. The Go readers of both repositories run the same file.
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { fetchRoot } from './backend'
import { count, field, list, object } from './json'

const setting = 'EAT_PORT_OFFSET'

// eachOffset sets EAT_PORT_OFFSET to each value of the file in turn, calls check
// with the file's base port and the port that value gives (undefined: the reader
// must refuse the value) and restores the setting.
export async function eachOffset(check: (value: string, base: number, port: number | undefined) => void | Promise<void>): Promise<void> {
  const cases: unknown = JSON.parse(readFileSync(join(fetchRoot, 'internal', 'ports', 'testdata', 'offsets.json'), 'utf8'))
  const base = count(cases, 'base')
  const accepted = Object.keys(object(field(cases, 'accepted')))
  const refused = list(cases, 'refused').map(String)
  const before = process.env[setting]
  try {
    for (const value of accepted) {
      process.env[setting] = value
      await check(value, base, base + count(cases, 'accepted', value))
    }
    for (const value of refused) {
      process.env[setting] = value
      await check(value, base, undefined)
    }
  } finally {
    if (before === undefined) delete process.env[setting]
    else process.env[setting] = before
  }
}
