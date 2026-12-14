import { expect, test, type Browser, type Locator, type Page } from '@playwright/test'

const password = 'correct-horse-battery-staple'

/** A new name every run, so the specs also work against a database that keeps its users. */
const uniqueName = (role: string) => `e2e-${role}-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 6)}`

/** The document's own text: collaborators' carets put their names inside the paragraphs. */
async function expectText(editor: Locator, text: string, timeout?: number) {
  await expect
    .poll(
      () =>
        editor.evaluate((el) => {
          const copy = el.cloneNode(true) as HTMLElement
          copy.querySelectorAll('.collaboration-carets__caret').forEach((caret) => caret.remove())
          return copy.textContent
        }),
      { timeout },
    )
    .toBe(text)
}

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

test('registers, creates a document, writes, reloads, and keeps the text', async ({ page }) => {
  await register(page, uniqueName('owner'))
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

test('two signed-in users co-edit the same document over WebSocket', async ({ browser }) => {
  const guestName = uniqueName('guest')
  const owner = await newUser(browser, uniqueName('writer'))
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

    // A collaborator's edit shows within 1 s, coalescing window (300 ms, #181) included.
    await ownerEditor.fill('Owner writes first.')
    await expectText(guestEditor, 'Owner writes first.', 1000)
    // End of the document: plain End does not move the caret on macOS.
    await guestEditor.press(process.platform === 'darwin' ? 'Meta+ArrowDown' : 'Control+End')
    await guestEditor.pressSequentially(' Guest writes live.')

    await expectText(ownerEditor, 'Owner writes first. Guest writes live.', 1000)
    await expectText(guestEditor, 'Owner writes first. Guest writes live.')
    await expect(owner.page.getByText('Saved', { exact: true })).toBeVisible()
    await expect(guest.page.getByText('Saved', { exact: true })).toBeVisible()
  } finally {
    await owner.context.close()
    await guest.context.close()
  }
})
