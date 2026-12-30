// Writes and what follows them: a resend that cannot be dropped halfway, a
// checkout answer that names no order, a placed order that leaves a newer address and basket alone, a total that
// follows a second price change, quick actions on a long board, an order that
// the service set back after an action, and a write that stays busy until the
// page shows its result. Answers are held or replaced in the browser so each
// window stays open as long as the test needs.

import { expect, test, type Page } from '@playwright/test'
import { siteURL } from './env'
import { gate } from './gate'
import { addToBasket, follow, orderCard } from './pages'
import { demo, person, useRoles } from './roles'

async function checkout(page: Page) {
  await addToBasket(page, 'MER-001', 'Nasi Lemak Ayam Goreng')
  await page.goto(siteURL + '/checkout', { waitUntil: 'networkidle' })
  await page.getByRole('main').getByLabel('Street address').fill('12 Jalan Telawi 3')
  await page.getByRole('main').getByLabel('Postcode').fill('59100')
}

const place = (page: Page) => page.getByRole('button', { name: /^Place order · RM / })

test.describe.serial('Writes and what follows them', () => {
  useRoles()

  test('a resend on its way cannot be dropped with Change the order instead', async ({ browser }) => {
    const customer = await person(browser, 'customer2@fetch.test')
    const resent = gate()
    let posts = 0
    await customer.route('**/orders', async (route) => {
      if (route.request().method() !== 'POST') return route.continue()
      if (++posts === 1) return route.abort('failed')
      await resent.opened
      // The app may have given up on this request by now.
      await route.continue().catch(() => undefined)
    })
    try {
      await checkout(customer)
      await place(customer).click()
      await customer.getByRole('button', { name: 'Send the same order again' }).click()
      await expect(customer.getByRole('button', { name: 'Change the order instead' })).toBeDisabled()
    } finally {
      resent.open()
      await customer.unroute('**/orders')
    }
  })

  test('a checkout answer without its order keeps the basket, and the same order sent again is found', async ({ browser }) => {
    const customer = await person(browser, 'customer2@fetch.test')
    const answers: object[] = [{ status: 'placed' }, { order: { id: '' } }, { order: { id: ' ' } }, { order: { id: 'ORD-' } }]
    const keys: (string | undefined)[] = []
    await customer.route('**/orders', async (route) => {
      if (route.request().method() !== 'POST') return route.continue()
      const answer = answers[keys.length]
      keys.push(route.request().headers()['idempotency-key'])
      if (!answer) return route.continue()
      await route.fulfill({ response: await route.fetch(), json: answer })
    })
    const lines = async () => {
      const basket: { lines?: unknown[] } = await customer.evaluate(() => JSON.parse(sessionStorage.getItem('fetch.basket') ?? '{}'))
      return basket.lines?.length ?? 0
    }
    try {
      await checkout(customer)
      await place(customer).click()
      const again = customer.getByRole('button', { name: 'Send the same order again' })
      for (const sent of answers.keys()) {
        await expect.poll(() => keys.length).toBe(sent + 1)
        await expect(again).toBeEnabled()
        await expect(customer.getByRole('alert').filter({ hasText: 'It may or may not have been placed.' })).toBeVisible()
        expect(await lines()).toBe(1)
        await again.click()
      }
      await expect(customer).toHaveURL(/\/my-orders\/ORD-\d+\?placed=1$/)
      expect(await lines()).toBe(0)
      expect(new Set(keys).size).toBe(1)
      expect(keys).toHaveLength(answers.length + 1)
    } finally {
      await customer.unroute('**/orders')
    }
  })

  test('an order placed while the address and basket changed leaves the newer ones', async ({ browser }) => {
    const customer = await person(browser, 'customer2@fetch.test')
    const placed = gate()
    await customer.route('**/orders', async (route) => {
      if (route.request().method() !== 'POST') return route.continue()
      const response = await route.fetch()
      await placed.opened
      await route.fulfill({ response }).catch(() => undefined)
    })
    try {
      await checkout(customer)
      await place(customer).click()
      // The header names the saved address, or asks for one.
      await customer.getByRole('banner').getByRole('button', { name: /^(Add a delivery address|12 Jalan Telawi 3)$/ }).click()
      const picker = customer.getByRole('dialog', { name: 'Deliver to' })
      await picker.getByLabel('Street address').fill('9 Jalan Ampang')
      await picker.getByLabel('Postcode').fill('50450')
      await picker.getByRole('button', { name: 'Save address' }).click()
      await follow(customer, '/store/MER-001')
      await customer.getByRole('button', { name: 'Add Teh Tarik to basket' }).click()
      const answered = customer.waitForResponse((response) => response.url().endsWith('/orders') && response.request().method() === 'POST')
      placed.open()
      await answered
      await expect(customer.getByRole('banner').getByRole('button', { name: /9 Jalan Ampang/ })).toBeVisible()
      const basket = await customer.evaluate(() => sessionStorage.getItem('fetch.basket'))
      expect(basket).toContain('Teh Tarik')
    } finally {
      placed.open()
      await customer.unroute('**/orders')
    }
  })

  test('a price that changes again while checkout reads the menu is in the lines and the total alike', async ({ browser }) => {
    const customer = await person(browser, 'customer1@fetch.test')
    await checkout(customer)
    const basket: { lines: { item: string; price_sen: number }[] } = await customer.evaluate(() => JSON.parse(sessionStorage.getItem('fetch.basket') ?? '{}'))
    const line = basket.lines[0]
    const setPrice = async (sen: number) => {
      const response = await fetch(`${siteURL}/inventory/items/${line.item}`, { method: 'PATCH', headers: { Authorization: `Bearer ${demo.token('merchant-001')}`, 'Content-Type': 'application/json' }, body: JSON.stringify({ price_sen: sen }) })
      expect(await response.text()).toContain(`"price_sen":${sen}`)
    }
    const cents = (text: string) => Number(text.replace(/^.*RM/s, '').replace(/\D/g, ''))
    const agreed = cents(await place(customer).innerText())
    await customer.route('**/inventory/merchants/*', async (route) => {
      await setPrice(line.price_sen + 2000)
      await route.continue()
    })
    try {
      await setPrice(line.price_sen + 1000)
      await place(customer).click()
      await expect(customer.getByRole('alert').filter({ hasText: 'The price has changed.' })).toBeVisible()
      const summary = customer.getByRole('complementary', { name: 'Order summary' })
      await expect.poll(async () => cents(await summary.getByRole('listitem').innerText())).toBe(line.price_sen + 2000)
      await expect.poll(async () => cents(await place(customer).innerText())).toBe(agreed + 2000)
    } finally {
      await customer.unroute('**/inventory/merchants/*')
      await setPrice(line.price_sen)
    }
  })

  test('quick actions on a long board move each order at once without reading the whole board again', async ({ browser }) => {
    const merchant = await person(browser, 'merchant1@fetch.test')
    // Seven pages of new orders, and one page for each of the other two statuses.
    const pages = 7
    let asked = 0
    const template = ((await demo.state('orders')).data as { orders: object[] }).orders[0]
    const order = (page: number, status: string) => ({ ...template, id: `ORD-${9000 + page}`, merchant: 'MER-001', status })
    const accepted = new Set<number>()
    await merchant.route('**/orders/merchant*', async (route) => {
      asked++
      const query = new URL(route.request().url()).searchParams
      const page = Number((query.get('after') ?? 'ORD-9000').slice(4)) - 8999
      const status = query.get('status') ?? ''
      const placed = status === 'placed'
      const numbers = placed ? [page].filter((n) => !accepted.has(n)) : status === 'accepted' ? [...accepted] : []
      await route.fulfill({ headers: { 'X-Service': 'orders' }, json: { items: numbers.map((n) => order(n, status)), ...(placed && page < pages ? { next: `ORD-${9000 + page}` } : {}) } })
    })
    await merchant.route('**/orders/accept/*', (route) => {
      const page = Number(route.request().url().slice(-4)) - 9000
      accepted.add(page)
      return route.fulfill({ headers: { 'X-Service': 'orders' }, json: { order: order(page, 'accepted') } })
    })
    try {
      await merchant.goto(siteURL + '/merchant', { waitUntil: 'networkidle' })
      await expect(orderCard(merchant, `ORD-${9000 + pages}`)).toBeVisible()
      asked = 0
      for (let page = 1; page <= pages; page++) {
        const card = orderCard(merchant, `ORD-${9000 + page}`)
        await card.getByRole('button', { name: 'Accept order' }).click()
        await expect(card.getByRole('button', { name: 'Mark ready for pickup' })).toBeVisible()
      }
      // A turn of the poll can fall between the clicks; a read for each action would ask for 63 pages.
      expect(asked).toBeLessThanOrEqual(2 * (pages + 2))
    } finally {
      await merchant.unroute('**/orders/merchant*')
      await merchant.unroute('**/orders/accept/*')
    }
  })

  test('an accepted order stays accepted over a read that began earlier, and a later read that shows it new again wins', async ({ browser }) => {
    const merchant = await person(browser, 'merchant1@fetch.test')
    const [earlier, later] = [gate(), gate()]
    const template = ((await demo.state('orders')).data as { orders: object[] }).orders[0]
    const order = (id: string, status: string) => ({ ...template, id, merchant: 'MER-001', status })
    // The second read begins before the action. From then on a second new order shows that a read has landed.
    let reads = 0
    await merchant.route('**/orders/merchant*', async (route) => {
      const placed = new URL(route.request().url()).searchParams.get('status') === 'placed'
      const read = placed ? ++reads : 0
      if (read === 2) await earlier.opened
      if (read > 2) await later.opened
      const items = [...(read > 0 ? [order('ORD-9001', 'placed')] : []), ...(read > 1 ? [order('ORD-9002', 'placed')] : [])]
      // The page may have given up on a held read by now.
      await route.fulfill({ headers: { 'X-Service': 'orders' }, json: { items } }).catch(() => undefined)
    })
    await merchant.route('**/orders/accept/*', (route) => route.fulfill({ headers: { 'X-Service': 'orders' }, json: { order: order('ORD-9001', 'accepted') } }))
    try {
      await merchant.goto(siteURL + '/merchant')
      const card = orderCard(merchant, 'ORD-9001')
      await expect(card.getByRole('button', { name: 'Accept order' })).toBeVisible()
      await expect.poll(() => reads).toBe(2)
      await card.getByRole('button', { name: 'Accept order' }).click()
      await expect(card.getByRole('button', { name: 'Mark ready for pickup' })).toBeVisible()
      earlier.open()
      await expect(orderCard(merchant, 'ORD-9002')).toBeVisible()
      expect(await card.getByRole('button').allInnerTexts()).toEqual(['Mark ready for pickup'])
      // The service holds the order as new again, as after a reset of the demo.
      later.open()
      await expect(card.getByRole('button', { name: 'Accept order' })).toBeVisible()
    } finally {
      earlier.open()
      later.open()
      await merchant.unroute('**/orders/merchant*')
      await merchant.unroute('**/orders/accept/*')
    }
  })

  test('an availability switch stays busy until the menu shows the change', async ({ browser }) => {
    const merchant = await person(browser, 'merchant1@fetch.test')
    const reread = gate()
    let written = false
    await merchant.route('**/inventory/merchants/*', async (route) => {
      if (written) await reread.opened
      await route.continue().catch(() => undefined)
    })
    try {
      await follow(merchant, '/merchant?view=menu')
      const toggle = merchant.getByRole('switch').first()
      await expect(toggle).toBeEnabled()
      const answered = merchant.waitForResponse((response) => response.request().method() === 'PATCH')
      written = true
      await toggle.dispatchEvent('click')
      await answered
      await expect(toggle).toBeDisabled()
      reread.open()
      await expect(toggle).toBeEnabled()
      await toggle.dispatchEvent('click')
      await expect(toggle).toBeEnabled()
    } finally {
      reread.open()
      await merchant.unroute('**/inventory/merchants/*')
    }
  })

  test('a cancelled order offers no second cancel while its page reads it again', async ({ browser }) => {
    const customer = await person(browser, 'customer3@fetch.test')
    await checkout(customer)
    await place(customer).click()
    await customer.waitForURL(/\/my-orders\/ORD-\d+\?placed=1$/)
    const id = new URL(customer.url()).pathname.split('/').pop() ?? ''
    const reread = gate()
    let cancelled = false
    await customer.route(`**/orders/detail/${id}`, async (route) => {
      if (cancelled) await reread.opened
      await route.continue().catch(() => undefined)
    })
    try {
      const main = customer.getByRole('main')
      await main.getByRole('button', { name: 'Cancel order', exact: true }).click()
      const answered = customer.waitForResponse(`**/orders/cancel/${id}`)
      cancelled = true
      await customer.getByRole('dialog').getByRole('button', { name: 'Cancel order' }).click()
      await answered
      await expect(main.getByRole('button', { name: 'Cancel order', exact: true })).toHaveCount(0)
      reread.open()
      await expect(main.getByRole('heading', { level: 1, name: 'Order cancelled' })).toBeVisible()
    } finally {
      reread.open()
      await customer.unroute(`**/orders/detail/${id}`)
    }
  })

})
