import { expect, test, type Browser, type Page } from '@playwright/test'

const password = 'correct-horse-battery-staple'

async function register(page: Page, username: string) {
  await page.goto('/register')
  await page.getByLabel('Username').fill(username)
  await page.getByLabel('Password').fill(password)
  await page.getByRole('button', { name: 'Create account' }).click()
  await expect(page.getByRole('heading', { name: 'Documents' })).toBeVisible()
}

async function createDocument(page: Page, title: string) {
  await page.getByRole('button', { name: 'New document' }).first().click()
  await page.getByRole('form', { name: 'New document' }).getByLabel('Title').fill(title)
  await page.getByRole('button', { name: 'Create document' }).click()
  await expect(page.getByRole('heading', { name: title })).toBeVisible()
}

async function newUser(browser: Browser, username: string) {
  const context = await browser.newContext()
  const page = await context.newPage()
  await register(page, username)
  return { context, page }
}

test('registers, creates a document, writes, reloads, and keeps the text', async ({ page }, testInfo) => {
  await register(page, `e2e-owner-${testInfo.retry}`)
  await createDocument(page, 'Release notes')

  const editor = page.getByRole('textbox', { name: 'Text of “Release notes”' })
  await expect(editor).toHaveAttribute('contenteditable', 'true')
  await editor.fill('A browser-visible persisted edit.')
  await expect(page.getByText('Saved', { exact: true })).toBeVisible()

  await page.reload()
  await expect(page.getByRole('textbox', { name: 'Text of “Release notes”' })).toContainText(
    'A browser-visible persisted edit.',
  )
})

test('two signed-in users co-edit the same document over WebSocket', async ({ browser }, testInfo) => {
  const ownerName = `e2e-writer-${testInfo.retry}`
  const guestName = `e2e-guest-${testInfo.retry}`
  const owner = await newUser(browser, ownerName)
  const guest = await newUser(browser, guestName)

  try {
    await createDocument(owner.page, 'Shared draft')
    const documentURL = owner.page.url()
    const documentID = new URL(documentURL).pathname.split('/').pop()
    expect(documentID).toBeTruthy()

    const status = await owner.page.evaluate(
      async ({ id, username }) => {
        const response = await fetch(`/api/documents/${id}/members/${username}`, {
          method: 'PUT',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ role: 'editor' }),
        })
        return response.status
      },
      { id: documentID, username: guestName },
    )
    expect(status).toBe(200)

    await guest.page.goto(documentURL)
    const ownerEditor = owner.page.getByRole('textbox', { name: 'Text of “Shared draft”' })
    const guestEditor = guest.page.getByRole('textbox', { name: 'Text of “Shared draft”' })
    await expect(ownerEditor).toHaveAttribute('contenteditable', 'true')
    await expect(guestEditor).toHaveAttribute('contenteditable', 'true')

    await ownerEditor.fill('Owner writes first.')
    await expect(guestEditor).toContainText('Owner writes first.')
    await guestEditor.press('End')
    await guestEditor.type(' Guest writes live.')

    await expect(ownerEditor).toContainText('Owner writes first. Guest writes live.')
    await expect(guestEditor).toContainText('Owner writes first. Guest writes live.')
    await expect(owner.page.getByText('Saved', { exact: true })).toBeVisible()
    await expect(guest.page.getByText('Saved', { exact: true })).toBeVisible()
  } finally {
    await owner.context.close()
    await guest.context.close()
  }
})
