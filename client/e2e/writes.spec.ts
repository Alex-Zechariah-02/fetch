// Writes and what follows them: a resend that cannot be dropped halfway, a
// placed order that leaves a newer address and basket alone, and a write that
// stays busy until the page shows its result. Answers are held in the browser
// so each window stays open as long as the test needs.

import { expect, test, type Page } from '@playwright/test'
import { siteURL } from './env'
import { addToBasket, follow } from './pages'
import { person, useRoles } from './roles'

// gate holds a route's answers until it is opened.
function gate() {
  let open = () => {}
  const opened = new Promise<void>((done) => { open = done })
  return { opened, open: () => open() }
}

async function checkout(page: Page) {
  await addToBasket(page, siteURL, 'MER-001', 'Nasi Lemak Ayam Goreng')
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
