// Accessibility checks across every signed-in shop role at desktop and phone widths.

import { test } from '@playwright/test'
import { siteURL } from './env'
import { accessible } from './pages'
import { person, useRoles } from './roles'

test.describe.serial('Signed-in accessibility on the real services', () => {
  useRoles()

  test('signed-in pages pass the accessibility rules at desktop and phone widths', async ({ browser }) => {
    for (const [email, routes] of [
      ['customer1@fetch.test', ['/', '/store/warung-nasi-lemak', '/my-orders', '/my-orders/ORD-1001', '/help', '/lab']],
      ['merchant1@fetch.test', ['/merchant', '/merchant?view=menu', '/merchant?view=sales']],
      ['rider1@fetch.test', ['/rider']],
      ['support1@fetch.test', ['/support']],
      ['admin1@fetch.test', ['/ops', '/ops?view=orders']],
    ] as const) {
      const page = await person(browser, email)
      for (const width of [1440, 375]) {
        await page.setViewportSize({ width, height: 900 })
        for (const route of routes) {
          await page.goto(siteURL + route, { waitUntil: 'networkidle' })
          await accessible(page, `${email} ${route} at ${width}px`)
        }
      }
      await page.setViewportSize({ width: 1440, height: 900 })
    }
  })
})
