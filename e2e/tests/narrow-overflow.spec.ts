import { expect, test, type Browser, type Locator, type Page } from '@playwright/test'

/**
 * #313: no horizontal scroll on phone widths. The editor header's status group
 * (status, "Retry now", avatars) could not wrap or shrink, and the dashboard's
 * "New document" button stuck out at 320 px. jsdom lays nothing out, so this
 * measures the boxes in a real browser.
 */

const password = 'correct-horse-battery-staple'
/** 320 px is the app's minimum width (global.css); 375 and 414 px are common phones. */
const PHONE_WIDTHS = [320, 375, 414]
const TITLE = 'Narrow header'
const OFFLINE_STATUS = 'Offline, changes not saved yet'

const uniqueName = (role: string) => `e2e-${role}-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 6)}`
/**
 * The longest username (32 characters, the backend's limit) with no hyphen to break
 * at and wide letters, so a shared document's "Owner: …" line is as wide as it gets.
 */
const longUniqueName = () => `${'w'.repeat(20)}${Date.now().toString(36)}${Math.random().toString(36).slice(2, 6)}`.slice(0, 32)

async function newUser(browser: Browser, role: string, { fakeClock = false, longName = false } = {}) {
  const username = longName ? longUniqueName() : uniqueName(role)
  const context = await browser.newContext({ viewport: { width: 414, height: 800 } })
  // Runs at the real pace until paused; must be installed before the app loads.
  if (fakeClock) await context.clock.install()
  const page = await context.newPage()
  await page.goto('/register')
  await page.getByLabel('Username').fill(username)
  await page.getByLabel('Password').fill(password)
  await page.getByRole('button', { name: 'Create account' }).click()
  await expect(page.getByRole('heading', { name: 'Documents' })).toBeVisible()
  return { username, context, page }
}

function editorOf(page: Page) {
  return page.getByRole('textbox', { name: `Text of “${TITLE}”` })
}

/** The page is no wider than the window; a failure names what sticks out. */
async function expectNoSidewaysScroll(page: Page, where: string, width: number) {
  const { scrollWidth, sticksOut } = await page.evaluate((w) => {
    const sticksOut = [...document.body.querySelectorAll('*')]
      .filter((el) => el.getBoundingClientRect().right > w + 0.5)
      .map((el) => `${el.tagName.toLowerCase()}.${[...el.classList].join('.')} to ${Math.round(el.getBoundingClientRect().right)}`)
    return { scrollWidth: document.documentElement.scrollWidth, sticksOut: sticksOut.slice(-3).join(', ') }
  }, width)
  expect(scrollWidth, `${where} scrolls sideways at ${width} px (${sticksOut})`).toBeLessThanOrEqual(width)
}

/** The element's whole box is inside the window, so it can be seen and pressed. */
async function expectInside(locator: Locator, name: string, width: number) {
  const box = await locator.boundingBox()
  expect(box, `${name} has a box at ${width} px`).not.toBeNull()
  expect(box!.x, `${name} left edge at ${width} px`).toBeGreaterThanOrEqual(0)
  expect(box!.x + box!.width, `${name} right edge at ${width} px`).toBeLessThanOrEqual(width + 0.5)
}

// Four accounts: register is limited to 10 per address and window, and the other specs use four.
test('the editor and the dashboard do not scroll sideways at 320 to 414 px', async ({ browser }) => {
  // The owner's long name shows as "Owner: …" on the guests' dashboards.
  const owner = await newUser(browser, 'narrow-owner', { fakeClock: true, longName: true })
  const guests = [await newUser(browser, 'narrow-b'), await newUser(browser, 'narrow-c'), await newUser(browser, 'narrow-d')]

  try {
    await owner.page.getByRole('button', { name: 'New document' }).first().click()
    await owner.page.getByRole('form', { name: 'New document' }).getByLabel('Title').fill(TITLE)
    await owner.page.getByRole('button', { name: 'Create document' }).click()
    await expect(editorOf(owner.page)).toHaveAttribute('contenteditable', 'true')
    const documentURL = owner.page.url()
    const documentID = new URL(documentURL).pathname.split('/').pop()
    expect(documentID).toBeTruthy()

    for (const guest of guests) {
      const status = await owner.page.evaluate(
        async ({ id, username }) => {
          const response = await fetch(`/api/documents/${id}/members/${username}`, {
            method: 'PUT',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ role: 'editor' }),
          })
          return response.status
        },
        { id: documentID, username: guest.username },
      )
      expect(status).toBe(200)
      await guest.page.goto(documentURL)
      await expect(editorOf(guest.page)).toHaveAttribute('contenteditable', 'true')
    }

    const bar = owner.page.locator('.app-header__bar')
    const people = bar.getByRole('list', { name: 'People in this document' })
    await expect(people.getByRole('listitem')).toHaveCount(4)

    await test.step('offline with unsaved changes: status, "Retry now" and four avatars', async () => {
      // The first reconnect attempt, 0.5 s after going offline, clears the other
      // people. Stopping the owner's timers keeps the widest header the issue
      // measured (status, "Retry now" and four avatars) on screen while it is measured.
      await owner.page.clock.pauseAt(await owner.page.evaluate(() => Date.now() + 200))
      await owner.context.setOffline(true)
      await editorOf(owner.page).pressSequentially('x')
      await expect(bar.getByText(OFFLINE_STATUS, { exact: true })).toBeVisible()
      await expect(bar.getByRole('button', { name: 'Retry now' })).toBeVisible()
      await expect(people.getByRole('listitem')).toHaveCount(4)

      for (const width of PHONE_WIDTHS) {
        await owner.page.setViewportSize({ width, height: 800 })
        await expectNoSidewaysScroll(owner.page, 'the editor', width)
        await expectInside(bar.getByText(OFFLINE_STATUS, { exact: true }), 'the status text', width)
        await expectInside(bar.getByRole('button', { name: 'Retry now' }), '"Retry now"', width)
        const badges = people.locator('.people__badge')
        for (let i = 0; i < (await badges.count()); i++) {
          const badge = badges.nth(i)
          if (await badge.isVisible()) await expectInside(badge, `avatar ${i + 1}`, width)
        }
      }
    })

    await test.step('the owner\'s dashboard at 320 px, before and after "New document"', async () => {
      const { page } = owner
      await owner.context.setOffline(false)
      await page.clock.resume()
      await expect(bar.getByText('Saved', { exact: true })).toBeVisible()
      await page.setViewportSize({ width: 320, height: 800 })
      await page.goto('/')
      await expect(page.getByRole('heading', { name: 'Documents' })).toBeVisible()
      // The owner's row has every action: Rename, Make a copy, Move to trash.
      await expect(page.getByRole('button', { name: `Move “${TITLE}” to the trash` })).toBeVisible()
      const newDocument = page.getByRole('button', { name: 'New document' }).first()
      await expectNoSidewaysScroll(page, 'the dashboard', 320)
      await expectInside(newDocument, '"New document"', 320)

      await newDocument.click()
      await expect(page.getByRole('form', { name: 'New document' })).toBeVisible()
      await expectNoSidewaysScroll(page, 'the dashboard with the new document form', 320)
    })

    await test.step('a guest\'s dashboard at 320 px: "Owner: …" with a 32-character name', async () => {
      const { page } = guests[0]
      await page.setViewportSize({ width: 320, height: 800 })
      await page.goto('/')
      await expect(page.getByRole('heading', { name: 'Documents' })).toBeVisible()
      const ownerCell = page.locator('.doc-row__meta[data-label="Owner"]', { hasText: owner.username })
      await expect(ownerCell).toBeVisible()
      await expectNoSidewaysScroll(page, 'a guest\'s dashboard', 320)
      await expectInside(ownerCell, 'the "Owner" line', 320)
    })
  } finally {
    for (const user of [owner, ...guests]) await user.context.close()
  }
})
