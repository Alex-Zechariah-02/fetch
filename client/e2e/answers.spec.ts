// How the app treats what it is given: a visitor's basket survives signing
// in, a lapsed person's does not, an unusable Fetch Accounts answer never becomes a session, a
// rider's board shows its page limit and delivery cap, a total whose delivery fee is unknown says so,
// a one-character search is counted as Inventory counts it, and an error code the app does not know is shown in plain words. The odd answers are written over real ones in the browser, as no Fetch
// service sends them.

import { expect, test, type Browser, type Page } from '@playwright/test'
import { siteURL } from './env'
import { gate } from './gate'
import { addToBasket, demoPassword, follow, orderCard, signIn } from './pages'
import { person, quiet, useRoles } from './roles'

// readyJob is a ready order no rider has taken, as Orders answers it.
const readyJob = {
  id: 'ORD-9001', customer: 'cust-001', merchant: 'MER-001', merchant_name: 'Warung Nasi Lemak',
  items: [{ item: 'ITM-001', name: 'Nasi Lemak Ayam Goreng', quantity: 1, unit_price_sen: 1290 }],
  subtotal_sen: 1290, delivery_fee_sen: 399, total_sen: 1689, payment: 'cash',
  address: { line1: '12 Jalan Telawi 3', line2: '', postcode: '59100', city: 'Kuala Lumpur', state: 'Wilayah Persekutuan Kuala Lumpur' },
  note: '', status: 'ready', rider: null, timeline: [{ status: 'ready', at: new Date().toISOString() }], created_at: new Date().toISOString(),
}

// riderTab is a visitor tab holding a stored session of Rider 1, for pages
// whose answers the test writes itself: no sign-in, so the file stays inside
// the gateway's sign-in rate. A request the test does not answer is sent with
// this unusable token and refused, which fails the test.
async function riderTab(browser: Browser): Promise<Page> {
  const tab = await person(browser, null)
  await tab.goto(siteURL + '/', { waitUntil: 'networkidle' })
  await tab.evaluate(() => {
    const user = { id: 'rider-01', name: 'Rider 1', email: 'rider1@fetch.test', roles: ['RIDER'], merchant: null, home: '/rider' }
    sessionStorage.setItem('fetch.session', JSON.stringify({ token: 'stored-for-this-test', expiresAt: Date.now() + 3_600_000, user }))
  })
  return tab
}

test.describe.serial('Answers the app is given', () => {
  useRoles()

  test('a total whose delivery fee is not known yet says so instead of passing off the subtotal as the price', async ({ browser }) => {
    const visitor = await person(browser, null)
    await addToBasket(visitor, 'MER-005', 'Full Cream Milk 1 L')
    await follow(visitor, '/cart')
    const total = visitor.getByRole('complementary', { name: 'Order total' })
    await expect(total.getByRole('definition').filter({ hasText: 'After sign-in' })).toBeVisible()
    await expect(total.getByRole('definition').last()).toHaveText(/^RM ?\d+\.\d{2} \+ delivery$/)
  })

  test('a search of one character counts it as Inventory does, so one emoji is never sent as two letters', async ({ browser }) => {
    const visitor = await person(browser, null)
    await visitor.goto(siteURL + '/', { waitUntil: 'networkidle' })
    await follow(visitor, '/?q=' + encodeURIComponent('😀'))
    await expect(visitor.getByText('Type at least two letters to search.')).toBeVisible()
  })

  test('a visitor keeps the basket and address they filled in when they sign in', async ({ browser }) => {
    const visitor = await person(browser, null)
    await addToBasket(visitor, 'MER-005', 'Full Cream Milk 1 L')
    await visitor.getByRole('button', { name: 'Add a delivery address' }).click()
    await visitor.getByLabel('Street address').fill('12 Jalan Telawi 3')
    await visitor.getByLabel('Postcode').fill('59100')
    await visitor.getByRole('button', { name: 'Save address' }).click()
    await expect(visitor.getByRole('button', { name: /12 Jalan Telawi 3/ })).toBeVisible()
    await visitor.goto(siteURL + '/checkout', { waitUntil: 'networkidle' })
    await signIn(visitor, 'customer2@fetch.test')
    await visitor.goto(siteURL + '/checkout', { waitUntil: 'networkidle' })
    await expect(visitor.getByText('Full Cream Milk 1 L').first()).toBeVisible()
    await expect(visitor.getByLabel('Street address')).toHaveValue('12 Jalan Telawi 3')
    await expect(visitor.getByLabel('Postcode')).toHaveValue('59100')
  })

  test('a next address that names another site leads home after sign-in', async ({ browser }) => {
    const visitor = await person(browser, null)
    // The test answers this sign-in itself, so the file stays inside the gateway's sign-in rate.
    const user = { id: 'cust-002', name: 'Customer 2', email: 'customer2@fetch.test', roles: ['CUSTOMER'], merchant: null, home: '/' }
    await visitor.route('**/accounts/login', (route) => route.fulfill({ json: { token: 'made-for-this-test', expires_at: new Date(Date.now() + 3_600_000).toISOString(), user } }))
    // The URL parser drops the tab, which leaves //example.com.
    await visitor.goto(siteURL + '/signin?next=' + encodeURIComponent('/\t/example.com'), { waitUntil: 'networkidle' })
    await visitor.getByLabel('Email').fill('customer2@fetch.test')
    await visitor.getByLabel('Password', { exact: true }).fill(demoPassword)
    await visitor.getByRole('button', { name: 'Sign in', exact: true }).click()
    await expect(visitor).toHaveURL(siteURL + '/')
  })

  test('the full-basket dialog leads to the basket, where an item can be removed', async ({ browser }) => {
    const visitor = await person(browser, null)
    await visitor.goto(siteURL + '/', { waitUntil: 'networkidle' })
    await visitor.evaluate((most) => {
      const lines = Array.from({ length: most }, (_, n) => ({ item: `ITM-9${n}`, name: `Item ${n}`, price_sen: 100, quantity: 1 }))
      sessionStorage.setItem('fetch.basket', JSON.stringify({ merchant: { id: 'MER-005', name: 'Fetch Mart Express' }, lines }))
    }, 20)
    await addToBasket(visitor, 'MER-005', 'Full Cream Milk 1 L')
    await visitor.getByRole('button', { name: 'Review basket' }).click()
    await expect(visitor).toHaveURL(siteURL + '/cart')
  })

  test('a session that lapsed before the page loaded leaves its basket to nobody', async ({ browser }) => {
    const customer = await person(browser, null)
    await signIn(customer, 'customer2@fetch.test')
    await addToBasket(customer, 'MER-005', 'Full Cream Milk 1 L')
    await expect.poll(() => customer.evaluate(() => sessionStorage.getItem('fetch.basket'))).toContain('Full Cream Milk 1 L')
    await customer.evaluate(() => {
      const raw = JSON.parse(sessionStorage.getItem('fetch.session') ?? '{}')
      if (typeof raw !== 'object' || raw === null) throw new Error('expected stored session object')
      sessionStorage.setItem('fetch.session', JSON.stringify({ ...raw, expiresAt: Date.now() - 1000 }))
    })
    await customer.reload({ waitUntil: 'networkidle' })
    expect(await customer.evaluate(() => sessionStorage.getItem('fetch.session'))).toBeNull()
    expect(await customer.evaluate(() => sessionStorage.getItem('fetch.basket'))).toBeNull()
  })

  test('a sign-in answer with an unreadable expiry, a foreign home page or no body is refused, and no refresh follows', async ({ browser }) => {
    for (const change of [{ expires_at: 'soon' }, { home: 'javascript:alert(1)' }, { empty: true }]) {
      const visitor = await person(browser, null)
      try {
        await visitor.route('**/accounts/login', async (route) => {
          const response = await route.fetch()
          if ('empty' in change) return route.fulfill({ response, body: '' })
          const raw: unknown = await response.json()
          if (typeof raw !== 'object' || raw === null || !('user' in raw) || typeof raw.user !== 'object' || raw.user === null) {
            throw new Error('unexpected login payload')
          }
          const answer = { ...raw, user: { ...raw.user } } as Record<string, unknown> & { user: Record<string, unknown> }
          if ('home' in change) answer.user.home = change.home
          else answer.expires_at = change.expires_at
          await route.fulfill({ response, json: answer })
        })
        await visitor.goto(siteURL + '/signin', { waitUntil: 'networkidle' })
        await visitor.getByLabel('Email').fill('customer1@fetch.test')
        await visitor.getByLabel('Password', { exact: true }).fill(demoPassword)
        await visitor.getByRole('button', { name: 'Sign in', exact: true }).click()
        await expect(visitor.getByRole('alert').filter({ hasText: 'Fetch couldn’t do this.' })).toBeVisible()
        await expect(visitor.getByRole('heading', { level: 1, name: 'Sign in to Fetch' })).toBeVisible()
        expect(await visitor.evaluate(() => sessionStorage.getItem('fetch.session'))).toBeNull()
        expect((await quiet(visitor)).filter((entry) => entry.startsWith('POST /accounts/'))).toEqual([])
      } finally {
        await visitor.unroute('**/accounts/login').catch(() => undefined)
      }
    }
  })

  test('a refreshed session already inside its refresh window is refreshed again after a pause, not in a loop', async ({ browser }) => {
    const visitor = await person(browser, null)
    const soon = () => new Date(Date.now() + 30_000).toISOString()
    let signedIn: Record<string, unknown> = {}
    let refreshes = 0
    try {
      await visitor.route('**/accounts/login', async (route) => {
        const response = await route.fetch()
        const raw: unknown = await response.json()
        if (typeof raw !== 'object' || raw === null) throw new Error('unexpected login payload')
        signedIn = { ...raw, expires_at: soon() }
        await route.fulfill({ response, json: signedIn })
      })
      await visitor.route('**/accounts/refresh', async (route) => {
        refreshes++
        await route.fulfill({ json: { ...signedIn, expires_at: soon() } })
      })
      await signIn(visitor, 'customer1@fetch.test')
      await expect.poll(() => refreshes).toBeGreaterThan(0)
      await quiet(visitor)
      // The first refresh is due at once; the minute run ahead allows one more.
      expect(refreshes).toBeLessThanOrEqual(2)
    } finally {
      await visitor.unroute('**/accounts/login').catch(() => undefined)
      await visitor.unroute('**/accounts/refresh').catch(() => undefined)
    }
  })

  test('a sign-in answer that arrives after a later sign-in in the same tab is dropped', async ({ browser }) => {
    const visitor = await person(browser, null)
    const held = gate()
    const handled = gate()
    try {
      await visitor.route('**/accounts/login', async (route) => {
        if (!route.request().postData()?.includes('customer1@')) return route.continue()
        const response = await route.fetch()
        await held.opened
        // The app may have given up on this request by now; the answer is still offered.
        await route.fulfill({ response }).catch(() => undefined)
        handled.open()
      })
      const submit = async (email: string) => {
        await visitor.getByLabel('Email').fill(email)
        await visitor.getByLabel('Password', { exact: true }).fill(demoPassword)
        await visitor.getByRole('button', { name: 'Sign in', exact: true }).click()
      }
      await visitor.goto(siteURL + '/signin', { waitUntil: 'networkidle' })
      await submit('customer1@fetch.test')
      await follow(visitor, '/')
      await expect(visitor.getByRole('heading', { level: 1, name: 'Sign in to Fetch' })).toHaveCount(0)
      await follow(visitor, '/signin')
      await submit('customer2@fetch.test')
      await expect(visitor.getByRole('heading', { level: 1, name: 'Sign in to Fetch' })).toHaveCount(0)
      held.open()
      await handled.opened
      // A minute run ahead and a round trip give the page time to handle the late answer.
      await quiet(visitor)
      const stored = await visitor.evaluate(() => JSON.parse(sessionStorage.getItem('fetch.session') ?? 'null'))
      expect(stored).toMatchObject({ user: { email: 'customer2@fetch.test' } })
    } finally {
      held.open()
      await visitor.unroute('**/accounts/login').catch(() => undefined)
    }
  })

  test('a sign-in answer that arrives after the person left the sign-in page keeps them where they went', async ({ browser }) => {
    const visitor = await person(browser, null)
    const held = gate()
    try {
      await visitor.route('**/accounts/login', async (route) => {
        const response = await route.fetch()
        await held.opened
        await route.fulfill({ response })
      })
      await visitor.goto(siteURL + '/signin', { waitUntil: 'networkidle' })
      await visitor.getByLabel('Email').fill('rider1@fetch.test')
      await visitor.getByLabel('Password', { exact: true }).fill(demoPassword)
      await visitor.getByRole('button', { name: 'Sign in', exact: true }).click()
      await follow(visitor, '/store/MER-005')
      await expect(visitor.getByRole('heading', { level: 1, name: 'Sign in to Fetch' })).toHaveCount(0)
      const answered = visitor.waitForResponse('**/accounts/login')
      held.open()
      await answered
      await quiet(visitor)
      expect(new URL(visitor.url()).pathname).toBe('/store/MER-005')
      await expect.poll(() => visitor.evaluate(() => sessionStorage.getItem('fetch.session'))).toContain('rider1@fetch.test')
    } finally {
      held.open()
      await visitor.unroute('**/accounts/login').catch(() => undefined)
    }
  })

  test('a list read across pages that stops at its page limit says older entries are not listed', async ({ browser }) => {
    const customer = await person(browser, 'customer1@fetch.test')
    let pages = 0
    await customer.route('**/support/mine*', async (route) => {
      const page = ++pages
      const ticket = { id: `TKT-${9000 + page}`, customer: 'cust-001', customer_name: 'Customer 1', order: null, request_ref: null, subject: `Request ${page}`, status: 'open', message_count: 1, preview: 'Waiting.', updated_at: new Date().toISOString() }
      await route.fulfill({ json: { items: [ticket], next: `page-${page + 1}` } })
    })
    try {
      await customer.goto(siteURL + '/help', { waitUntil: 'networkidle' })
      await expect(customer.getByRole('link').filter({ hasText: 'Request ' })).toHaveCount(20)
      await expect(customer.getByText('Showing your most recent requests. Older ones are not listed here.')).toBeVisible()
    } finally {
      await customer.unroute('**/support/mine*')
    }
  })

  test('the rider board says when more ready jobs wait than it shows', async ({ browser }) => {
    const rider = await riderTab(browser)
    await rider.route('**/orders/jobs*', (route) => route.fulfill({ headers: { 'X-Service': 'orders' }, json: { available: [readyJob], mine: [], next: readyJob.id } }))
    try {
      await rider.goto(siteURL + '/rider', { waitUntil: 'networkidle' })
      await expect(orderCard(rider, readyJob.id)).toBeVisible()
      await expect(rider.getByText('Showing the 50 jobs waiting longest. Newer ones appear here as these are taken.')).toBeVisible()
    } finally {
      await rider.unroute('**/orders/jobs*')
    }
  })

  test('a rider carrying the most deliveries is told why a job was refused', async ({ browser }) => {
    const rider = await riderTab(browser)
    await rider.route('**/orders/jobs*', (route) => route.fulfill({ headers: { 'X-Service': 'orders' }, json: { available: [readyJob], mine: [] } }))
    await rider.route('**/orders/pickup/*', (route) => route.fulfill({ status: 409, headers: { 'X-Service': 'orders' }, json: { error: 'delivery_limit', message: 'Deliver one of your orders before taking another job.', field: '' } }))
    try {
      await rider.goto(siteURL + '/rider', { waitUntil: 'networkidle' })
      await orderCard(rider, readyJob.id).getByRole('button', { name: 'Take this job' }).click()
      await expect(orderCard(rider, readyJob.id)).toContainText('You’re already carrying 20 deliveries.')
      await expect(orderCard(rider, readyJob.id)).toContainText('Deliver one of your orders before taking another job.')
    } finally {
      await rider.unroute('**/orders/jobs*')
      await rider.unroute('**/orders/pickup/*')
    }
  })

  test('an error code the app does not know is shown in plain words, whoever answers', async ({ browser }) => {
    const visitor = await person(browser, null)
    const answer = async (page: Page, status: number, headers: Record<string, string>) => {
      await page.route('**/*', (route) =>
        route.request().resourceType() === 'fetch' && route.request().method() === 'GET'
          ? route.fulfill({ status, headers, json: { error: 'constructor' } })
          : route.continue(),
      )
      try {
        await page.goto(siteURL + '/store/MER-005', { waitUntil: 'networkidle' })
      } finally {
        await page.unroute('**/*')
      }
    }
    await answer(visitor, 400, {})
    await expect(visitor.getByRole('alert').filter({ hasText: 'Fetch answered with an error (400).' }).first()).toBeVisible()
    await answer(visitor, 409, { 'X-Service': 'constructor' })
    await expect(visitor.getByRole('alert').filter({ hasText: 'Fetch couldn’t do this.' }).first()).toContainText('constructor')
  })
})
