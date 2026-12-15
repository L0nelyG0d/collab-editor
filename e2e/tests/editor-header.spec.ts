import { expect, test, type Locator, type Page } from '@playwright/test'

/**
 * #301: the editor header between 600 and 1000 px. The document title collapsed
 * to 0 px and the page controls overflowed into the username. These specs measure
 * the boxes the browser lays out, which jsdom cannot.
 */

const password = 'correct-horse-battery-staple'
/** Narrower than this, a title shows too little to tell documents apart. */
const MIN_TITLE_WIDTH = 120
/** 320 px is the app's minimum width (global.css); 1280 px is a common laptop. */
const WIDTHS = [320, 480, 600, 601, 700, 800, 900, 1000, 1100, 1280]
const LONG_TITLE = 'Quarterly planning notes for the editor header layout and everything else'

/** Long on purpose: a username longer than its 14ch slot, like the QA account in the report. */
const uniqueName = () => `e2e-header-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 6)}`

async function register(page: Page) {
  await page.goto('/register')
  await page.getByLabel('Username').fill(uniqueName())
  await page.getByLabel('Password').fill(password)
  await page.getByRole('button', { name: 'Create account' }).click()
  await expect(page.getByRole('heading', { name: 'Documents' })).toBeVisible()
}

async function openNewDocument(page: Page, title: string) {
  await page.goto('/')
  await page.getByRole('button', { name: 'New document' }).first().click()
  await page.getByRole('form', { name: 'New document' }).getByLabel('Title').fill(title)
  await page.getByRole('button', { name: 'Create document' }).click()
  await expect(page.getByRole('textbox', { name: `Text of “${title}”` })).toHaveAttribute('contenteditable', 'true')
  await expect(page.getByText('Saved', { exact: true })).toBeVisible()
  await expect(page.getByRole('list', { name: 'People in this document' })).toBeVisible()
}

/** Every element in the header bar that must stay readable and clickable. */
function headerParts(page: Page, title: string): Record<string, Locator> {
  const bar = page.locator('.app-header__bar')
  const button = (name: string) => bar.getByRole('button', { name, exact: true })
  return {
    brand: bar.getByRole('link', { name: 'Collab editor' }),
    title: bar.getByRole('heading', { name: title }),
    status: bar.locator('.sync-status'),
    people: bar.getByRole('list', { name: 'People in this document' }),
    comments: button('Comments'),
    versions: button('Versions'),
    file: button('File'),
    share: button('Share'),
    username: bar.locator('.app-header__user'),
    logout: button('Log out'),
  }
}

type Box = { x: number; y: number; width: number; height: number }

/** The overlap of two boxes; touching edges (and sub-pixel rounding) do not count. */
function overlap(a: Box, b: Box): number {
  const w = Math.min(a.x + a.width, b.x + b.width) - Math.max(a.x, b.x)
  const h = Math.min(a.y + a.height, b.y + b.height) - Math.max(a.y, b.y)
  return w > 0.5 && h > 0.5 ? w * h : 0
}

async function checkHeader(page: Page, title: string, width: number) {
  const parts = headerParts(page, title)
  const boxes: Record<string, Box> = {}
  for (const [name, locator] of Object.entries(parts)) {
    const box = await locator.boundingBox()
    expect(box, `${name} has a box at ${width} px`).not.toBeNull()
    boxes[name] = box!
  }

  // The title stays a usable heading, not a 0 px one.
  await expect(parts.title, `title visible at ${width} px`).toBeVisible()
  const fit = await parts.title.evaluate((el) => ({
    scrollWidth: el.scrollWidth,
    clientWidth: el.clientWidth,
    textOverflow: getComputedStyle(el).textOverflow,
  }))
  expect(boxes.title.width, `title width at ${width} px`).toBeGreaterThanOrEqual(
    Math.min(MIN_TITLE_WIDTH, fit.scrollWidth),
  )
  // A title that does not fit ends in an ellipsis instead of being cut mid-letter.
  if (fit.scrollWidth > fit.clientWidth) expect(fit.textOverflow).toBe('ellipsis')

  // Nothing overlaps, and nothing leaves the window.
  const names = Object.keys(boxes)
  for (let i = 0; i < names.length; i++) {
    const a = boxes[names[i]]
    expect(a.x, `${names[i]} left edge at ${width} px`).toBeGreaterThanOrEqual(0)
    expect(a.x + a.width, `${names[i]} right edge at ${width} px`).toBeLessThanOrEqual(width + 0.5)
    for (let j = i + 1; j < names.length; j++) {
      expect(overlap(a, boxes[names[j]]), `${names[i]} overlaps ${names[j]} at ${width} px`).toBe(0)
    }
  }
  expect(await page.evaluate(() => document.documentElement.scrollWidth), `page scrolls sideways at ${width} px`).toBeLessThanOrEqual(width)
}

// One account for both steps: register is rate limited per address (10 per window).
test('the editor header keeps a readable title and no overlaps from 320 to 1280 px', async ({ page }) => {
  await page.setViewportSize({ width: 900, height: 800 })
  await register(page)

  await test.step('at 900x800 the title shows and Share does not cover the username', async () => {
    await openNewDocument(page, 'QA 900')
    await expect(page.getByRole('heading', { name: 'QA 900' })).toBeVisible()
    await checkHeader(page, 'QA 900', 900)
    // A short title is shown whole.
    const cut = await page.getByRole('heading', { name: 'QA 900' }).evaluate((el) => el.scrollWidth > el.clientWidth)
    expect(cut).toBe(false)
  })

  await test.step('a long title at every width', async () => {
    await page.setViewportSize({ width: 1280, height: 800 })
    await openNewDocument(page, LONG_TITLE)
    for (const width of WIDTHS) {
      await page.setViewportSize({ width, height: 800 })
      await checkHeader(page, LONG_TITLE, width)
    }
  })
})
