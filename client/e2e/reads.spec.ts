// What the app reads: a shop list that spans pages is read whole, a click on a
// link keeps the running page while a read is pending, a free delivery gives
// only a reason the app knows, and a session whose refresh fails is retried
// until its token ends, never after.

import { expect, test } from '@playwright/test'
import { siteURL } from './env'
import { addToBasket, signIn } from './pages'
import { person, quiet, useRoles } from './roles'

const isObject = (value: unknown): value is Record<string, unknown> => typeof value === 'object' && value !== null

test.describe.serial('Reads', () => {
  useRoles()

  test('shops on a second page of the list are counted and shown', async ({ browser }) => {
    const visitor = await person(browser, null)
    const later = {
      id: 'MER-901', name: 'Second Page Kitchen', section: 'food', category: 'malay', area: 'Bangsar',
      delivery_minutes: { min: 10, max: 20 }, delivery_fee_sen: 399, open: true,
    }
    let firstPage = 0
    try {
      await visitor.route(/\/inventory\/merchants\?section=food/, async (route) => {
        if (new URL(route.request().url()).searchParams.get('after') === 'page-2') {
          await route.fulfill({ json: { items: [later] } })
          return
        }
        const response = await route.fetch()
        const raw: unknown = await response.json()
        if (!isObject(raw) || !Array.isArray(raw.items)) throw new Error('unexpected shop list')
        firstPage = raw.items.length
        await route.fulfill({ response, json: { ...raw, next: 'page-2' } })
      })
      await visitor.goto(siteURL + '/', { waitUntil: 'networkidle' })
      await expect(visitor.getByRole('navigation', { name: 'Sections' })).toContainText(`${firstPage + 1} restaurants`)
      await visitor.goto(siteURL + '/food', { waitUntil: 'networkidle' })
      await expect(visitor.getByRole('link', { name: /Second Page Kitchen/ })).toBeVisible()
    } finally {
      await visitor.context().close()
    }
  })

  test('a click on a link while a read is pending keeps the running page', async ({ browser }) => {
    const visitor = await person(browser, null)
    let release = () => {}
    const answered = new Promise<void>((resolve) => {
      release = resolve
    })
    try {
      await visitor.route(/\/inventory\/merchants\?section=mart/, async (route) => {
        await answered
        await route.continue()
      })
      await visitor.goto(siteURL + '/', { waitUntil: 'domcontentloaded' })
      await visitor.evaluate(() => {
        document.documentElement.dataset.kept = 'yes'
      })
      await visitor.getByRole('navigation', { name: 'Sections' }).getByRole('link', { name: /Mart/ }).click()
      await expect(visitor).toHaveURL(siteURL + '/mart')
      await expect(visitor.getByRole('heading', { level: 1, name: 'Fetch Mart' })).toBeVisible()
      release()
      await expect(visitor.getByText(/^\d+ shops delivering/)).toBeVisible()
      await expect(visitor.locator('html')).toHaveAttribute('data-kept', 'yes')
    } finally {
      release()
      await visitor.context().close()
    }
  })

  test('a free delivery with a reason the app does not know shows no reason', async ({ browser }) => {
    const customer = await person(browser, 'customer1@fetch.test')
    await customer.route('**/orders/quote*', (route) =>
      route.fulfill({ json: { merchant: 'MER-001', delivery_fee_sen: 0, free_delivery: true, reason: 'loyalty' } }))
    try {
      await addToBasket(customer, siteURL, 'MER-001', 'Nasi Lemak Ayam Goreng')
      await customer.goto(siteURL + '/cart', { waitUntil: 'networkidle' })
      await expect(customer.getByText('Free', { exact: true })).toBeVisible()
      await expect(customer.getByText(/^Free because/)).toHaveCount(0)
    } finally {
      await customer.unroute('**/orders/quote*')
    }
  })

  test('a session whose refresh fails is retried until its token ends, and never after', async ({ browser }) => {
    const visitor = await person(browser, null)
    const life = 120
    const step = 5
    let elapsed = 0
    const tries: number[] = []
    try {
      await visitor.route('**/accounts/login', async (route) => {
        const response = await route.fetch()
        const raw: unknown = await response.json()
        if (!isObject(raw)) throw new Error('unexpected login payload')
        await route.fulfill({ response, json: { ...raw, expires_at: new Date(Date.now() + life * 1000).toISOString() } })
      })
      await visitor.route('**/accounts/refresh', async (route) => {
        tries.push(elapsed)
        await route.fulfill({ status: 503, json: { error: 'gateway_unavailable' } })
      })
      await signIn(visitor, siteURL, 'customer1@fetch.test')
      while (elapsed < life) {
        await visitor.clock.fastForward(step * 1000)
        elapsed += step
        // One round trip lets the page handle the answer to a refresh it just sent.
        await visitor.evaluate(() => undefined)
      }
      expect(tries.length).toBeGreaterThanOrEqual(4)
      expect(tries.at(-1)).toBeGreaterThanOrEqual(life - 30)
      expect((await quiet(visitor)).filter((entry) => entry.endsWith('/accounts/refresh'))).toEqual([])
    } finally {
      await visitor.context().close()
    }
  })
})
