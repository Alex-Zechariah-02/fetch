// Development observation only. Production acceptance runs on the native
// gateway with its unchanged content policy in the other suites.

import { resolve } from 'node:path'
import { createServer, type ViteDevServer } from 'vite'
import { expect, test, type BrowserContext } from '@playwright/test'
import { deployment, type Demo } from './env'
import { record, shot } from './pages'

test.describe.serial('Fetch app development server observation', () => {
  let demo: Demo | undefined
  let vite: ViteDevServer | undefined
  let context: BrowserContext | undefined
  test.afterAll(async () => {
    const results = await Promise.allSettled([context?.close(), vite?.close(), demo?.stop()])
    const failed = results.find((result): result is PromiseRejectedResult => result.status === 'rejected')
    if (failed) throw failed.reason
  })

  test('the development server sends API paths to the gateway, never to a service, and shows its answer', async ({ browser }) => {
    const activeDemo = deployment()
    demo = activeDemo
    activeDemo.setup()
    await activeDemo.start()
    const server = await createServer({ configFile: resolve('vite.config.ts') })
    vite = server
    await server.listen()
    const developmentURL = `http://localhost:${server.config.server.port}`
    expect(server.config.server.host).toBe('localhost')
    expect(server.config.server.port).toBe(Number(process.env.E2E_DEV_PORT ?? 5174))
    expect(server.config.server.strictPort).toBe(true)

    const browserContext = await browser.newContext({ viewport: { width: 1440, height: 900 } })
    context = browserContext
    const page = await browserContext.newPage()
    const answers: { path: string; status: number; ref: string | undefined }[] = []
    page.on('response', (response) => {
      const path = new URL(response.url()).pathname
      if (path.startsWith('/inventory/')) answers.push({ path, status: response.status(), ref: response.headers()['x-request-id'] })
    })
    await page.goto(developmentURL + '/', { waitUntil: 'networkidle' })
    await expect(page.getByRole('heading', { level: 1, name: 'What can we fetch for you?' })).toBeVisible()
    // A first start may reload the page once its dependencies are prepared,
    // so the reads are awaited through the reference the page shows.
    const shown = page.getByTitle(/^Full reference [0-9a-f]{32}$/).first()
    await expect(shown).toBeVisible({ timeout: 30_000 })
    const title = await shown.getAttribute('title')
    expect(title).toMatch(/^Full reference [0-9a-f]{32}$/)
    const ref = (title ?? '').replace(/^Full reference /, '')
    // Each API read was answered by the gateway, which recorded it under its
    // reference; the page shows one of them.
    expect(answers.map((a) => a.ref)).toContain(ref)
    for (const answer of answers) {
      expect(answer.ref, answer.path).toMatch(/^[0-9a-f]{32}$/)
      expect(activeDemo.events(answer.ref).length, answer.path).toBeGreaterThan(0)
    }
    for (const count of Object.values(await activeDemo.counts())) expect(count).toBe(0)
    await shot(page, 'client-dev-1440')
    record('client-development-only', { answers, port: server.config.server.port, productionAcceptance: false })
  })
})
