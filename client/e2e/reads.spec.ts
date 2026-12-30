// What the app reads: a shop list that spans pages is read whole, for its
// count and for a shop's address, a click on a link keeps the running page
// while a read is pending, a page that cannot be drawn leaves the rest of the
// app in place, a free delivery gives only a reason the app knows,
// and a session whose refresh fails is retried until its token ends, never after.

import { expect, test } from '@playwright/test'
import { siteURL } from './env'
import { gate } from './gate'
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
  })

  test('a shop on a second page of the list opens by its readable address', async ({ browser }) => {
    const visitor = await person(browser, null)
    await visitor.route(/\/inventory\/merchants(\?|$)/, async (route) => {
      if (new URL(route.request().url()).searchParams.get('after') === 'page-2') return route.continue({ url: siteURL + '/inventory/merchants' })
      await route.fulfill({ json: { items: [], next: 'page-2' } })
    })
    await visitor.goto(siteURL + '/store/warung-nasi-lemak', { waitUntil: 'networkidle' })
    await expect(visitor.getByRole('heading', { level: 1, name: 'Warung Nasi Lemak' })).toBeVisible()
  })

  test('a shop not among the pages read is not called missing while pages are left', async ({ browser }) => {
    const visitor = await person(browser, null)
    await visitor.route(/\/inventory\/merchants(\?|$)/, (route) => route.fulfill({ headers: { 'X-Service': 'inventory' }, json: { items: [], next: 'more' } }))
    await visitor.goto(siteURL + '/store/warung-nasi-lemak', { waitUntil: 'networkidle' })
    await expect(visitor.getByRole('alert').filter({ hasText: 'Fetch couldn’t do this.' })).toContainText('Answered by Inventory')
    await expect(visitor.getByText('This shop isn’t on Fetch')).toHaveCount(0)
  })

  test('a click on a link while a read is pending keeps the running page', async ({ browser }) => {
    const visitor = await person(browser, null)
    const answered = gate()
    try {
      await visitor.route(/\/inventory\/merchants\?section=mart/, async (route) => {
        await answered.opened
        await route.continue()
      })
      await visitor.goto(siteURL + '/', { waitUntil: 'domcontentloaded' })
      await visitor.evaluate(() => {
        document.documentElement.dataset.kept = 'yes'
      })
      await visitor.getByRole('navigation', { name: 'Sections' }).getByRole('link', { name: /Mart/ }).click()
      await expect(visitor).toHaveURL(siteURL + '/mart')
      await expect(visitor.getByRole('heading', { level: 1, name: 'Fetch Mart' })).toBeVisible()
      answered.open()
      await expect(visitor.getByText(/^\d+ shops delivering/)).toBeVisible()
      await expect(visitor.locator('html')).toHaveAttribute('data-kept', 'yes')
    } finally {
      answered.open()
    }
  })

  test('a page that cannot show its answer says so, and the rest of the app still works', async ({ browser }) => {
    const operator = await person(browser, 'admin1@fetch.test')
    await operator.route('**/reports/sales', (route) =>
      route.fulfill({ json: { months: [{ month: 'soon', section: 'food', orders: 1, revenue_sen: 100 }] } }))
    const notice = operator.getByRole('alert').filter({ hasText: 'This page couldn’t be shown' })
    try {
      await operator.goto(siteURL + '/ops', { waitUntil: 'networkidle' })
      await expect(notice).toBeVisible()
      await operator.getByRole('link', { name: 'Security lab' }).click()
      await expect(operator.getByRole('heading', { level: 1 })).toBeVisible()
      await expect(notice).toHaveCount(0)
      await operator.goBack()
      await expect(notice).toBeVisible()
    } finally {
      await operator.unroute('**/reports/sales')
    }
    await notice.getByRole('button', { name: 'Reload the page' }).click()
    await expect(operator.getByRole('heading', { name: 'Revenue by month' })).toBeVisible()
  })

  test('a free delivery with a reason the app does not know shows no reason', async ({ browser }) => {
    const customer = await person(browser, 'customer1@fetch.test')
    await customer.route('**/orders/quote*', (route) =>
      route.fulfill({ json: { merchant: 'MER-001', delivery_fee_sen: 0, free_delivery: true, reason: 'loyalty' } }))
    try {
      await addToBasket(customer, 'MER-001', 'Nasi Lemak Ayam Goreng')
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
    await signIn(visitor, 'customer1@fetch.test')
    while (elapsed < life) {
      await visitor.clock.fastForward(step * 1000)
      elapsed += step
      // One round trip lets the page handle the answer to a refresh it just sent.
      await visitor.evaluate(() => undefined)
    }
    expect(tries.length).toBeGreaterThanOrEqual(4)
    expect(tries.at(-1)).toBeGreaterThanOrEqual(life - 30)
    expect((await quiet(visitor)).filter((entry) => entry.endsWith('/accounts/refresh'))).toEqual([])
  })
})
