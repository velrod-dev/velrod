import { admin } from './people.ts'
import { expect, test } from './velrod.ts'

test.use({ storageState: { cookies: [], origins: [] } })

test('signs in, back to the page asked for, and out again', async ({ page }) => {
  await page.goto('/nodes')
  await expect(page.getByRole('heading', { name: 'Sign in to Velrod' })).toBeVisible()

  await page.getByRole('textbox', { name: 'Email' }).fill(admin.email)
  await page.getByLabel('Password', { exact: true }).fill('not their password')
  await page.getByRole('button', { name: 'Sign in' }).click()
  await expect(page.getByRole('alert')).toContainText("Couldn't sign in")

  await page.getByLabel('Password', { exact: true }).fill(admin.password)
  await page.getByRole('button', { name: 'Sign in' }).click()
  await expect(page.getByRole('heading', { name: 'Nodes', level: 1 })).toBeVisible()

  await page.getByRole('button', { name: admin.name }).click()
  await page.getByRole('menuitem', { name: 'Sign out' }).click()
  await expect(page.getByRole('heading', { name: 'Sign in to Velrod' })).toBeVisible()

  // The session is over, not only its page
  await page.goto('/projects')
  await expect(page.getByRole('heading', { name: 'Sign in to Velrod' })).toBeVisible()
})
