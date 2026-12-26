// Recovery from an unknown outcome and from slow or crowded answers: a refused
// resend that keeps its order, a reloaded checkout that shows what it resends,
// a sign-out that a late sign-in cannot undo, a stock change that is never
// altered, and a merchant's board that reads only its live orders.

import { expect, test, type Page } from '@playwright/test'
import { siteURL } from './env'
import { gate } from './gate'
import { addToBasket, demoPassword, follow, orderCard } from './pages'
import { demo, person, quiet, since, useRoles } from './roles'

const elsewhere = { street: '9 Jalan Ampang', postcode: '50450', note: 'Leave it with the guard' }

// loseAnswer places a wallet order to another address with a note, whose answer never arrives.
async function loseAnswer(page: Page) {
  await addToBasket(page, 'MER-001', 'Teh Tarik')
  await page.goto(siteURL + '/checkout', { waitUntil: 'networkidle' })
  const main = page.getByRole('main')
  await main.getByLabel('Street address').fill(elsewhere.street)
  await main.getByLabel('Postcode').fill(elsewhere.postcode)
  await main.getByLabel('Note for the shop').fill(elsewhere.note)
  await main.getByLabel('Fetch wallet').check()
  await page.route('**/orders', async (route) => {
    if (route.request().method() !== 'POST') return route.continue()
    await route.fetch()
    await route.abort('connectionreset')
  })
  await main.getByRole('button', { name: /^Place order · RM / }).click()
  await expect(page.getByRole('alert').filter({ hasText: 'No answer about your order.' })).toBeVisible()
  await page.unroute('**/orders')
}

const resend = (page: Page) => page.getByRole('button', { name: 'Send the same order again' })

test.describe.serial('Recovery', () => {
  useRoles()

  test('a resend refused before Orders looks up its key keeps the same order, which the next resend places once', async ({ browser }) => {
    const customer = await person(browser, 'customer2@fetch.test')
    const before = (await demo.receipts('orders')).length
    const wallet = async () => ((await demo.state('orders')).data as { wallets: Record<string, number> }).wallets['cust-002']
    const start = await wallet()
    await loseAnswer(customer)
    const charged = await wallet()
    expect(charged).toBeLessThan(start)
    for (const [refusal, shown] of [
      [{ status: 429, json: { error: 'rate_limited' } }, 'Answered by the Fetch gateway · 429'],
      [{ status: 401, headers: { 'X-Service': 'orders' }, json: { error: 'gateway_assertion_required' } }, 'Answered by Orders · 401'],
    ] as const) {
      await customer.route('**/orders', (route) => (route.request().method() === 'POST' ? route.fulfill(refusal) : route.continue()))
      try {
        await resend(customer).click()
        await expect(customer.getByRole('alert').filter({ hasText: shown })).toBeVisible()
      } finally {
        await customer.unroute('**/orders')
      }
      await expect(customer.getByRole('alert').filter({ hasText: 'It may or may not have been placed.' })).toBeVisible()
      await expect(customer.getByRole('button', { name: /^Place order/ })).toHaveCount(0)
    }
    await resend(customer).click()
    await customer.waitForURL(/\/my-orders\/ORD-\d+\?placed=1$/)
    const sent = (await since('orders', before)).filter((r) => r.method === 'POST' && r.target === '/orders')
    expect(sent.map((r) => r.status)).toEqual([201, 201])
    expect(await wallet()).toBe(charged)
  })

  test('a checkout opened again after a lost answer shows the address, note and payment its resend sends', async ({ browser }) => {
    const customer = await person(browser, 'customer2@fetch.test')
    await customer.evaluate(() => sessionStorage.removeItem('fetch.address'))
    await loseAnswer(customer)
    await customer.reload({ waitUntil: 'networkidle' })
    const main = customer.getByRole('main')
    await expect(resend(customer)).toBeEnabled()
    await expect(main.getByLabel('Street address')).toHaveValue(elsewhere.street)
    await expect(main.getByLabel('Postcode')).toHaveValue(elsewhere.postcode)
    await expect(main.getByLabel('Note for the shop')).toHaveValue(elsewhere.note)
    await expect(main.getByLabel('Fetch wallet')).toBeChecked()
    const request = customer.waitForRequest((r) => r.method() === 'POST' && new URL(r.url()).pathname === '/orders')
    await resend(customer).click()
    expect((await request).postDataJSON()).toMatchObject({ address: { line1: elsewhere.street, postcode: elsewhere.postcode }, note: elsewhere.note, payment: 'wallet' })
    await customer.waitForURL(/\/my-orders\/ORD-\d+\?placed=1$/)
  })

  test('an order sent about a day ago is not sent again without a look at My orders', async ({ browser }) => {
    const customer = await person(browser, 'customer2@fetch.test')
    await loseAnswer(customer)
    const before = (await demo.receipts('orders')).length
    await expect(resend(customer)).toBeEnabled()
    await customer.evaluate(() => {
      const now = Date.now.bind(Date)
      Date.now = () => now() + 24 * 60 * 60 * 1000
    })
    await resend(customer).click()
    await expect(resend(customer)).toHaveCount(0)
    await expect(customer.getByText('sending it again could place it twice')).toBeVisible()
    await expect(customer.getByRole('link', { name: 'Check My orders' })).toBeVisible()
    await customer.getByRole('button', { name: 'Change the order instead' }).click()
    await expect(customer.getByRole('button', { name: /^Place order · RM / })).toBeEnabled()
    const sent = (await since('orders', before)).filter((r) => r.method === 'POST' && r.target === '/orders')
    expect(sent).toEqual([])
  })

  test('a price that changed after checkout opened charges nothing until the new total is agreed to', async ({ browser }) => {
    const customer = await person(browser, 'customer1@fetch.test')
    await addToBasket(customer, 'MER-001', 'Teh Tarik')
    await customer.goto(siteURL + '/checkout', { waitUntil: 'networkidle' })
    const main = customer.getByRole('main')
    await main.getByLabel('Street address').fill(elsewhere.street)
    await main.getByLabel('Postcode').fill(elsewhere.postcode)
    await main.getByLabel('Fetch wallet').check()
    const place = main.getByRole('button', { name: /^Place order · RM / })
    const agreed = await place.innerText()
    const basket: { lines: { item: string; price_sen: number }[] } = await customer.evaluate(() => JSON.parse(sessionStorage.getItem('fetch.basket') ?? '{}'))
    const line = basket.lines[0]
    const setPrice = async (sen: number) => {
      const response = await fetch(`${siteURL}/inventory/items/${line.item}`, { method: 'PATCH', headers: { Authorization: `Bearer ${demo.token('merchant-001')}`, 'Content-Type': 'application/json' }, body: JSON.stringify({ price_sen: sen }) })
      expect(await response.text()).toContain(`"price_sen":${sen}`)
    }
    const wallet = async () => ((await demo.state('orders')).data as { wallets: Record<string, number> }).wallets['cust-001']
    const start = await wallet()
    await setPrice(line.price_sen + 1000)
    try {
      await place.click()
      await expect(customer.getByRole('alert').filter({ hasText: 'The price has changed.' })).toContainText('Answered by Orders · 409')
      expect(await wallet()).toBe(start)
      const cents = (text: string) => Number(text.replace(/\D/g, ''))
      await expect(place).toBeEnabled()
      const renewed = cents(await place.innerText())
      expect(renewed).toBe(cents(agreed) + 1000)
      // The lines follow, so the summary adds up to the total on the button.
      await expect.poll(async () => cents(await main.getByRole('complementary', { name: 'Order summary' }).getByRole('listitem').innerText().then((text) => text.replace(/^.*RM/s, '')))).toBe(line.price_sen + 1000)
      // The new total is on the button also when the menu cannot be read again.
      await setPrice(line.price_sen + 2000)
      await customer.route('**/inventory/merchants/*', (route) => route.abort('failed'))
      await place.click()
      await expect.poll(async () => cents(await place.innerText())).toBe(renewed + 1000)
      await customer.unroute('**/inventory/merchants/*')
      await place.click()
      await customer.waitForURL(/\/my-orders\/ORD-\d+\?placed=1$/)
      expect(await wallet()).toBe(start - renewed - 1000)
    } finally {
      await setPrice(line.price_sen)
    }
  })

  test('a sign-in answer that arrives after a sign-out leaves the tab signed out', async ({ browser }) => {
    const visitor = await person(browser, null)
    const held = gate()
    const handled = gate()
    try {
      const submit = async (email: string) => {
        await visitor.getByLabel('Email').fill(email)
        await visitor.getByLabel('Password', { exact: true }).fill(demoPassword)
        await visitor.getByRole('button', { name: 'Sign in', exact: true }).click()
      }
      await visitor.goto(siteURL + '/signin', { waitUntil: 'networkidle' })
      await submit('customer1@fetch.test')
      await expect(visitor.getByRole('button', { name: /^Account: Customer 1/ })).toBeVisible()
      await visitor.route('**/accounts/login', async (route) => {
        const response = await route.fetch()
        await held.opened
        // The app may have given up on this request by now; the answer is still offered.
        await route.fulfill({ response }).catch(() => undefined)
        handled.open()
      })
      await follow(visitor, '/signin')
      await submit('customer3@fetch.test')
      await visitor.getByRole('button', { name: /^Account: Customer 1/ }).click()
      await visitor.getByRole('menuitem', { name: 'Sign out' }).click()
      await expect(visitor.getByRole('link', { name: 'Sign in' })).toBeVisible()
      held.open()
      await handled.opened
      // A minute run ahead and a round trip give the page time to handle the late answer.
      await quiet(visitor)
      expect(await visitor.evaluate(() => sessionStorage.getItem('fetch.session'))).toBeNull()
      await expect(visitor.getByRole('link', { name: 'Sign in' })).toBeVisible()
    } finally {
      held.open()
      await visitor.unroute('**/accounts/login').catch(() => undefined)
    }
  })

  test('a session the gateway ends does not stop a sign-in in progress', async ({ browser }) => {
    const visitor = await person(browser, null)
    const held = gate()
    try {
      const submit = async (email: string) => {
        await visitor.getByLabel('Email').fill(email)
        await visitor.getByLabel('Password', { exact: true }).fill(demoPassword)
        await visitor.getByRole('button', { name: 'Sign in', exact: true }).click()
      }
      await visitor.goto(siteURL + '/signin', { waitUntil: 'networkidle' })
      await submit('customer1@fetch.test')
      await expect(visitor.getByRole('button', { name: /^Account: Customer 1/ })).toBeVisible()
      await visitor.route('**/accounts/login', async (route) => {
        const response = await route.fetch()
        await held.opened
        await route.fulfill({ response }).catch(() => undefined)
      })
      await visitor.route('**/orders/mine*', (route) => route.fulfill({ status: 401, json: { error: 'unauthenticated' } }))
      await follow(visitor, '/signin')
      await submit('customer3@fetch.test')
      await follow(visitor, '/my-orders')
      await expect(visitor.getByRole('button', { name: /^Account: Customer 1/ })).toHaveCount(0)
      await visitor.unroute('**/orders/mine*')
      held.open()
      await expect(visitor.getByRole('button', { name: /^Account: Customer 3/ })).toBeVisible()
    } finally {
      held.open()
      await visitor.unroute('**/accounts/login').catch(() => undefined)
    }
  })

  test('a stock change is sent as typed or refused with a reason, never altered', async ({ browser }) => {
    const merchant = await person(browser, 'merchant5@fetch.test')
    await merchant.goto(siteURL + '/merchant?view=menu', { waitUntil: 'networkidle' })
    const bread = merchant.getByRole('listitem').filter({ hasText: 'Wholemeal Bread' })
    const change = bread.getByLabel('Change stock by')
    const adjust = bread.getByRole('button', { name: 'Adjust' })
    const reason = bread.getByText('Enter a whole number from -100 to 100, not 0.')
    // U+2212 is the minus sign that a word processor writes.
    for (const text of ['1.5', '\u{2212}10', '1e2', '-1000', '101', '0']) {
      await change.fill(text)
      await expect(change, text).toHaveValue(text)
      await expect(adjust, text).toBeDisabled()
      await expect(reason, text).toBeVisible()
    }
    for (const [text, delta] of [['+3', 3], ['-3', -3]] as const) {
      await change.fill(text)
      await expect(reason).toHaveCount(0)
      const request = merchant.waitForRequest((r) => r.method() === 'PATCH')
      await adjust.click()
      expect((await request).postDataJSON()).toEqual({ delta })
      await expect(bread.getByText('Stock updated.')).toBeVisible()
    }
  })

  test('the merchant board asks for live orders only, a long queue is asked for no more often than a short one, and no order leaves the board as it moves on', async ({ browser }) => {
    const merchant = await person(browser, 'merchant1@fetch.test')
    // Seven pages of new orders; the other two statuses have one page each.
    const pages = 7
    const asked: string[] = []
    // moved: another tab accepts the oldest order while the board is read, after its new orders were.
    let moved = false
    const oldest = `ORD-${9000 + pages}`
    const template = ((await demo.state('orders')).data as { orders: object[] }).orders[0]
    await merchant.route('**/orders/merchant*', async (route) => {
      const query = new URL(route.request().url()).searchParams
      const status = query.get('status') ?? ''
      asked.push(status)
      const page = Number((query.get('after') ?? 'ORD-9000').slice(4)) - 8999
      const id = status === 'placed' ? `ORD-${9000 + page}` : oldest
      const items = status === 'placed' || (moved && status === 'accepted') ? [{ ...template, id, merchant: 'MER-001', status }] : []
      await route.fulfill({ headers: { 'X-Service': 'orders' }, json: { items, ...(status === 'placed' && page < pages ? { next: id } : {}) } })
    })
    // A read asks for the ready orders last. It may start after the poll that this looks at.
    const turn = async () => {
      await merchant.clock.runFor(5000)
      await expect.poll(() => asked.length === 0 || asked.at(-1) === 'ready').toBe(true)
    }
    const minute = async () => {
      asked.length = 0
      for (let step = 0; step < 12; step++) await turn()
      await expect.poll(() => asked.at(-1)).toBe('ready')
    }
    try {
      await merchant.goto(siteURL + '/merchant', { waitUntil: 'networkidle' })
      // The oldest order, on the last page, is on the board.
      const card = orderCard(merchant, oldest)
      await expect(card.getByRole('button', { name: 'Accept order' })).toBeVisible()
      expect(new Set(asked)).toEqual(new Set(['placed', 'accepted', 'ready']))
      // Nine pages of three lists take three turns: four reads a minute, or five when the clock runs on.
      await minute()
      expect(asked.length).toBeLessThanOrEqual(5 * (pages + 2))
      moved = true
      await minute()
      await expect(card.getByRole('button', { name: 'Mark ready for pickup' })).toBeVisible()
      await expect(card).toHaveCount(1)
    } finally {
      await merchant.unroute('**/orders/merchant*')
    }
  })
})
