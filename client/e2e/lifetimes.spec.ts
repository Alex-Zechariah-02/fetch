// What the shop keeps when an answer, a page or the address moves on: a
// paged read whose cursor cannot be sent, the search boxes after a search,
// a copied reference that changed, a reply typed or read while one is sent,
// a request created after Help was left, a sign-in answered after its page
// was left, a resolved request, and an order whose route the policy gives back.
// Answers the test controls are written over real ones in the browser.

import { expect, test, type Page, type Route } from '@playwright/test'
import { siteURL } from './env'
import { gate } from './gate'
import { demoPassword, follow } from './pages'
import { person, quiet, useRoles } from './roles'

type Message = { from: 'customer' | 'agent'; author: string; author_name: string; body: string; at: string }

function ticket(id: string, status: 'open' | 'resolved', messages: Message[]) {
  return { id, customer: 'cust-001', customer_name: 'Customer 1', order: null, request_ref: null, subject: 'Missing item', status, messages, created_at: new Date().toISOString() }
}

const message = (body: string): Message => ({ from: 'customer', author: 'cust-001', author_name: 'Customer 1', body, at: new Date().toISOString() })

const support = (route: Route, body: unknown) => route.fulfill({ headers: { 'X-Service': 'support' }, json: body })

function searchBox(page: Page) {
  return page.getByRole('searchbox', { name: 'Search dishes, shops or groceries' }).filter({ visible: true })
}

test.describe.serial('What the shop keeps', () => {
  useRoles()

  test('a list whose next cursor cannot be sent ends its read with a problem instead of loading for ever', async ({ browser }) => {
    const customer = await person(browser, 'customer1@fetch.test')
    // A lone surrogate is valid JSON text but cannot be put in an address.
    const lone = String.fromCharCode(0xd800)
    await customer.route('**/support/mine*', (route) => route.fulfill({ headers: { 'X-Service': 'support' }, json: { items: [], next: lone } }))
    try {
      await follow(customer, '/help')
      await expect(customer.getByRole('region', { name: 'Your requests' }).getByRole('button', { name: 'Try again' })).toBeVisible()
    } finally {
      await customer.unroute('**/support/mine*')
    }
  })

  test('both search boxes show the search in the address, after Back and after a resize', async ({ browser }) => {
    const visitor = await person(browser, null)
    await visitor.goto(siteURL + '/', { waitUntil: 'networkidle' })
    await searchBox(visitor).fill('nasi')
    await searchBox(visitor).press('Enter')
    await expect(visitor).toHaveURL(/\/\?q=nasi$/)
    await visitor.goBack()
    await expect(visitor).toHaveURL(siteURL + '/')
    await expect(searchBox(visitor)).toHaveValue('')
    await searchBox(visitor).fill('roti')
    await searchBox(visitor).press('Enter')
    await expect(visitor).toHaveURL(/\/\?q=roti$/)
    await visitor.setViewportSize({ width: 390, height: 800 })
    await expect(searchBox(visitor)).toHaveValue('roti')
  })

  test('a reference copied before the problem changed is not shown as copied for the new one', async ({ browser }) => {
    const customer = await person(browser, 'customer1@fetch.test')
    const refs = ['a'.repeat(32), 'b'.repeat(32)]
    let reads = 0
    await customer.route('**/orders/detail/ORD-9999', (route) => {
      const ref = refs[Math.min(reads++, 1)]
      return route.fulfill({ status: 500, headers: { 'X-Service': 'orders', 'X-Request-Id': ref }, json: { error: 'internal', message: 'Something broke.' } })
    })
    try {
      await follow(customer, '/my-orders/ORD-9999')
      await expect(customer.getByTitle(`Full reference ${refs[0]}`)).toBeVisible()
      await customer.evaluate(() => {
        navigator.clipboard.writeText = () => new Promise<void>((done) => { Reflect.set(window, 'copied', done) })
      })
      await customer.getByRole('button', { name: 'Copy full reference' }).click()
      await customer.getByRole('button', { name: 'Try again' }).click()
      await expect(customer.getByTitle(`Full reference ${refs[1]}`)).toBeVisible()
      // The copy settles and the page draws once; "copied" would show for 1.6 s.
      await customer.evaluate(async () => {
        const copied: unknown = Reflect.get(window, 'copied')
        if (typeof copied === 'function') copied()
        await new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done)))
      })
      expect(await customer.getByRole('button', { name: 'Full reference copied' }).count()).toBe(0)
    } finally {
      await customer.unroute('**/orders/detail/ORD-9999')
    }
  })

  test('a reply typed while the previous one is sent stays in the box', async ({ browser }) => {
    const customer = await person(browser, 'customer1@fetch.test')
    let messages = [message('Where is my drink?')]
    const sent = gate()
    await customer.route('**/support/ticket/TKT-9101', (route) => support(route, { ticket: ticket('TKT-9101', 'open', messages) }))
    await customer.route('**/support/reply/TKT-9101', async (route) => {
      await sent.opened
      messages = [...messages, message(route.request().postDataJSON().message)]
      await support(route, { ticket: ticket('TKT-9101', 'open', messages) })
    })
    try {
      await follow(customer, '/help/TKT-9101')
      const box = customer.getByLabel('Reply to Fetch support')
      await box.fill('First answer')
      await customer.getByRole('button', { name: 'Send reply' }).click()
      await box.fill('Second answer')
      sent.open()
      await expect(customer.getByRole('list', { name: 'Conversation' })).toContainText('First answer')
      await expect(box).toHaveValue('Second answer')
    } finally {
      sent.open()
      await customer.unroute('**/support/ticket/TKT-9101')
      await customer.unroute('**/support/reply/TKT-9101')
    }
  })

  test('a sent reply stays in the box until the conversation shows it', async ({ browser }) => {
    const customer = await person(browser, 'customer1@fetch.test')
    let messages = [message('Where is my drink?')]
    const reread = gate()
    let replied = false
    await customer.route('**/support/ticket/TKT-9102', async (route) => {
      const shown = messages
      if (replied) await reread.opened
      await support(route, { ticket: ticket('TKT-9102', 'open', shown) })
    })
    await customer.route('**/support/reply/TKT-9102', async (route) => {
      messages = [...messages, message(route.request().postDataJSON().message)]
      replied = true
      await support(route, { ticket: ticket('TKT-9102', 'open', messages) })
    })
    try {
      await follow(customer, '/help/TKT-9102')
      const box = customer.getByLabel('Reply to Fetch support')
      await box.fill('Please check')
      const asked = customer.waitForRequest((request) => replied && request.url().endsWith('/support/ticket/TKT-9102'))
      await customer.getByRole('button', { name: 'Send reply' }).click()
      await asked
      await expect(box).toHaveValue('Please check')
      reread.open()
      await expect(customer.getByRole('list', { name: 'Conversation' })).toContainText('Please check')
      await expect(box).toHaveValue('')
    } finally {
      reread.open()
      await customer.unroute('**/support/ticket/TKT-9102')
      await customer.unroute('**/support/reply/TKT-9102')
    }
  })

  test('a request created after the person left Help keeps them where they went', async ({ browser }) => {
    const customer = await person(browser, 'customer1@fetch.test')
    const created = gate()
    await customer.route('**/support/tickets', async (route) => {
      if (route.request().method() !== 'POST') return route.continue()
      const response = await route.fetch()
      await created.opened
      await route.fulfill({ response })
    })
    try {
      await follow(customer, '/help')
      await customer.getByLabel('What is it about?').fill('Missing item')
      await customer.getByLabel('What happened?').fill('The drink was not in the bag.')
      await customer.getByRole('button', { name: 'Send to Fetch support' }).click()
      await follow(customer, '/my-orders')
      const answered = customer.waitForResponse('**/support/tickets')
      created.open()
      await answered
      await quiet(customer)
      expect(new URL(customer.url()).pathname).toBe('/my-orders')
    } finally {
      created.open()
      await customer.unroute('**/support/tickets')
    }
  })

  test('a sign-in answered after the person left the page keeps them where they went', async ({ browser }) => {
    const visitor = await person(browser, null)
    const answered = gate()
    const chunk = gate()
    await visitor.route('**/accounts/login', async (route) => {
      const response = await route.fetch()
      await answered.opened
      await route.fulfill({ response })
    })
    try {
      await visitor.goto(siteURL + '/signin', { waitUntil: 'networkidle' })
      // The lab's code arrives only after the answer, so the sign-in page is still hidden, not gone, when it lands.
      await visitor.route('**/assets/*.js', async (route) => {
        await chunk.opened
        await route.continue()
      })
      await visitor.getByLabel('Email', { exact: true }).fill('customer1@fetch.test')
      await visitor.getByLabel('Password', { exact: true }).fill(demoPassword)
      await visitor.getByRole('button', { name: 'Sign in', exact: true }).click()
      const asked = visitor.waitForRequest('**/assets/*.js')
      await follow(visitor, '/lab')
      await asked
      const done = visitor.waitForResponse('**/accounts/login')
      answered.open()
      await done
      chunk.open()
      await quiet(visitor)
      expect(new URL(visitor.url()).pathname).toBe('/lab')
    } finally {
      answered.open()
      chunk.open()
      await visitor.unroute('**/accounts/login')
      await visitor.unroute('**/assets/*.js')
    }
  })

  test('a resolved request is not read again', async ({ browser }) => {
    const customer = await person(browser, 'customer1@fetch.test')
    await customer.route('**/support/ticket/TKT-9103', (route) => support(route, { ticket: ticket('TKT-9103', 'resolved', [message('Thanks, sorted.')]) }))
    try {
      await follow(customer, '/help/TKT-9103')
      await expect(customer.getByText('This request is resolved.')).toBeVisible()
      const made = await quiet(customer)
      expect(made.filter((entry) => entry === 'GET /support/ticket/TKT-9103')).toEqual([])
    } finally {
      await customer.unroute('**/support/ticket/TKT-9103')
    }
  })

  test('an order page the gateway has no route for is asked for again, and shows the order once the route is back', async ({ browser }) => {
    const customer = await person(browser, 'customer1@fetch.test')
    const order = {
      id: 'ORD-9998', customer: 'cust-001', merchant: 'MER-001', merchant_name: 'Warung Nasi Lemak',
      items: [{ item: 'ITM-001', name: 'Nasi Lemak Ayam Goreng', quantity: 1, unit_price_sen: 1290 }],
      subtotal_sen: 1290, delivery_fee_sen: 399, total_sen: 1689, payment: 'cash',
      address: { line1: '12 Jalan Telawi 3', line2: '', postcode: '59100', city: 'Kuala Lumpur', state: 'Wilayah Persekutuan Kuala Lumpur' },
      note: '', status: 'placed', rider: null, timeline: [{ status: 'placed', at: new Date().toISOString() }], created_at: new Date().toISOString(),
    }
    let routed = false
    await customer.route('**/orders/detail/ORD-9998', (route) =>
      // Without X-Service the answer is the gateway's own.
      routed ? route.fulfill({ headers: { 'X-Service': 'orders' }, json: { order } }) : route.fulfill({ status: 404, json: { error: 'not_found' } }))
    try {
      await follow(customer, '/my-orders/ORD-9998')
      await expect(customer.getByText('Answered by the Fetch gateway · 404')).toBeVisible()
      routed = true
      await quiet(customer)
      await expect(customer.getByRole('heading', { level: 1, name: 'Placed' })).toBeVisible()
    } finally {
      await customer.unroute('**/orders/detail/ORD-9998')
    }
  })
})
