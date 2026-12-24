// Shared set-up for the site specs: the Fetch app behind a gateway whose
// confirmed policy allows only the shop's own pages and assets and refuses
// every API call, in one browser context that records every request, console
// line, content-policy violation and script dialog.
import { readdirSync, statSync } from 'node:fs'
import { join } from 'node:path'
import { expect, test, type BrowserContext, type Page } from '@playwright/test'
import { administrator, AdminApi, deployment, siteURL, type Demo } from './env'
import { watchPolicy } from './pages'

export let demo: Demo
export let context: BrowserContext
export let site: Page
// Emptied at the start of each spec file, so they hold one file's run only.
export const requests: string[] = []
export const consoleLines: string[] = []
export const violations: string[] = []
const dialogs: string[] = []

export function scriptDialogs(): number {
  return dialogs.length
}

// files lists every file of a directory tree; it walks only the app's own build output.
export function files(dir: string): string[] {
  return readdirSync(dir).flatMap((name) => {
    const path = join(dir, name)
    return statSync(path).isDirectory() ? files(path) : [path]
  })
}

// open loads a page route and waits until every read it started has an answer;
// the test's own time limit bounds the wait.
export async function open(page: Page, route: string) {
  await page.goto(siteURL + route, { waitUntil: 'networkidle' })
  await expect(page.locator('main')).toBeVisible()
  await expect(page.locator('[aria-busy="true"]')).toHaveCount(0)
}

// quietPages checks that no page met a content-policy violation or script
// dialog since the last check.
function quietPages() {
  const met = { violations: violations.splice(0), dialogs: dialogs.splice(0) }
  expect(met).toEqual({ violations: [], dialogs: [] })
}

function clean() {
  const secret = demo.file('service.secret').trim()
  expect(consoleLines.filter((line) => line.includes(secret) || /eyJ[\w-]+\.[\w-]+\./.test(line)), 'console').toEqual([])
  expect(requests.filter((url) => url.includes(secret)), 'requests').toEqual([])
  quietPages()
}

export function useSite() {
  test.beforeAll(async ({ browser }) => {
    requests.length = 0
    consoleLines.length = 0
    violations.length = 0
    dialogs.length = 0
    demo = deployment()
    const secret = demo.setup()
    await demo.start()
    const api = new AdminApi()
    const password = `Site-Admin-${crypto.randomUUID()}`
    await api.enrol(administrator, secret, password)
    await api.signIn(administrator, password)
    await api.shopOnly(demo)
    // A common desktop size: the site is a full desktop website.
    context = await browser.newContext({ viewport: { width: 1440, height: 900 } })
    await watchPolicy(context, violations)
    context.on('request', (r) => requests.push(r.url()))
    context.on('console', (m) => consoleLines.push(m.text()))
    context.on('page', (page) =>
      page.on('dialog', (dialog) => {
        dialogs.push(dialog.message())
        void dialog.dismiss()
      }),
    )
    site = await context.newPage()
  })

  test.afterEach(quietPages)

  test.afterAll(async () => {
    try {
      if (demo) clean()
    } finally {
      await context?.close()
      await demo?.stop()
    }
  })
}
