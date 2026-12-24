// The client suite's own harness: the isolation ports, the recorded backend
// source identity, the start and cleanup of a demonstration, and the plain
// files beside the code: the load run's plan and the deployment page's rules.
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { expect, test } from '@playwright/test'
import { resolveConfig } from 'vite'
import { eachOffset } from '../../e2e/offsets'
import { processes } from '../../e2e/demo'
import { offsetPort } from '../../e2e/ports'
import topology from '../../e2e/topology.json' with { type: 'json' }
import { cycle, seconds } from '../../load/plan'
import { adminURL, controls, Demo, gatewayIdentity, prepared, siteURL } from './env'

test('the browser harness and development proxy honor the selected isolation ports', async () => {
  // Independent expectations keep an offset accidentally omitted by the helper
  // from choosing both the request target and its expected value.
  const offset = Number(process.env.EAT_PORT_OFFSET ?? 0)
  expect(adminURL).toBe(`http://127.0.0.1:${9440 + offset}`)
  expect(siteURL).toBe(`http://127.0.0.2:${9480 + offset}`)
  expect(Object.values(controls)).toEqual([
    `http://127.0.0.1:${9601 + offset}`,
    `http://127.0.0.1:${9602 + offset}`,
    `http://127.0.0.1:${9603 + offset}`,
    `http://127.0.0.1:${9604 + offset}`,
    `http://127.0.0.1:${9605 + offset}`,
  ])
  const config = await resolveConfig({}, 'serve')
  const proxy = config.server.proxy!['^/((inventory|orders|reports|accounts)(/|$)|support/)']
  expect(proxy).toMatchObject({ target: `http://127.0.0.2:${9480 + offset}` })
  if (process.env.E2E_DEV_PORT) expect(config.server.port).toBe(Number(process.env.E2E_DEV_PORT))
})

test('the port offset accepts and refuses the shared values', async () => {
  await eachOffset((value, base, port) => {
    if (port === undefined) expect(() => offsetPort(base), `offset "${value}"`).toThrow('EAT_PORT_OFFSET')
    else expect(offsetPort(base), `offset "${value}"`).toBe(port)
  })
})

test('the selected backend records its actual source identity', () => {
  expect(gatewayIdentity()).toMatchObject({ source: process.env.E2E_BACKEND_SOURCE ?? 'head' })
  expect(gatewayIdentity()).toHaveProperty('source_sha256', expect.stringMatching(/^[a-f0-9]{64}$/))
  expect(gatewayIdentity()).toHaveProperty('diff_sha256', expect.stringMatching(/^[a-f0-9]{64}$/))
})

test('failed demo startup can still be cleaned up', async () => {
  const { bin } = prepared()
  // Deliberately omit setup: the owned demo exits before opening listeners.
  const demo = new Demo(bin, '')
  await expect(demo.start()).rejects.toThrow('demo run exited')
  const stopped = await Promise.race([
    demo.stop().then(() => true),
    new Promise<boolean>((done) => setTimeout(() => done(false), 1000)),
  ])
  expect.soft(stopped, 'client teardown waited for an exit that already happened').toBe(true)
})

test('a start that times out also reports a stop that failed', async () => {
  class Stuck extends Demo {
    override async stop() {
      await super.stop()
      throw new Error('processes may remain')
    }
  }
  const start = new Stuck(prepared().bin, '').start({ wait: -1 })
  await expect(start).rejects.toThrow(/demo run not ready[^]*processes may remain/)
})

test('process IDs are read whatever the padding, from whole lines only', () => {
  expect(processes('  orders process 7\r\n  gateway       process 12\n  support   process 3')).toEqual({ orders: 7, gateway: 12 })
})

test('a load duration is whole seconds, and another form is refused by name', () => {
  expect(seconds('WARMUP', '90s')).toBe(90)
  for (const value of ['1m', '1m30s', '90', '']) expect(() => seconds('WARMUP', value), `"${value}"`).toThrow('WARMUP')
})

test('the load cycle gives each class its share, and refuses a share it cannot give', () => {
  const { kinds }: { kinds: { class: string; path: string; share: number }[] } = JSON.parse(readFileSync(join('..', 'load', 'mix.json'), 'utf8'))
  const round = cycle(kinds)
  for (const kind of kinds) expect(round.filter((other) => other === kind).length / round.length, kind.path).toBe(kind.share / 100)
  const mix = (...shares: number[]) => shares.map((share, i) => ({ class: `class-${i}`, path: '/', share }))
  expect(() => cycle(mix(99.9, 0.1))).toThrow('class-0')
  expect(() => cycle(mix(50, 33.3, 16.7))).toThrow('class-1')
  expect(() => cycle(mix(100, 0))).toThrow('class-1')
  expect(() => cycle(mix(50, 25))).toThrow('75')
})

test('the firewall rule of the deployment page opens every port of the Fetch host, at any offset', () => {
  const ports = [topology.site, ...topology.services.map(({ api }) => api)].map((address) => Number(address.split(':')[1]))
  const moved = (port: number) => `$((${port}+${'$'}{EAT_PORT_OFFSET:-0}))`
  const page = readFileSync(join('..', 'deploy', 'README.md'), 'utf8')
  expect(page).toContain(`from <gateway-ip> to any port ${moved(Math.min(...ports))}:${moved(Math.max(...ports))}\n`)
})
