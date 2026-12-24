import { card, expect, panel, test, unique } from './velrod.ts'

test('an admin invites a viewer, who sees everything and changes nothing', async ({ page, project, api, browser }) => {
  const service = await api.addIdleService(project, 'Web')
  const email = `${unique('vera').replace(' ', '-')}@example.com`

  await page.goto('/users')
  await page.getByRole('link', { name: 'Invite someone' }).click()
  await page.getByRole('textbox', { name: 'Email' }).fill(email)
  await page.getByRole('radio', { name: 'Viewer' }).check()
  await page.getByRole('button', { name: 'Make invitation link' }).click()
  const link = await page.getByRole('figure', { name: 'Invitation link' }).getByRole('code').innerText()

  // In a browser of their own, signed in as no one
  const context = await browser.newContext({ storageState: { cookies: [], origins: [] } })
  const vera = await context.newPage()
  await vera.goto(link)
  await expect(vera.getByText('Ada Admin invited you as a viewer.')).toBeVisible()
  await vera.getByRole('textbox', { name: 'Name' }).fill('Vera Viewer')
  await vera.getByLabel('Password', { exact: true }).fill('patiently watching harbours')
  await vera.getByRole('button', { name: 'Join Velrod' }).click()

  await expect(vera.getByRole('heading', { name: 'Overview', level: 1 })).toBeVisible()
  await expect(vera.getByText('View only')).toBeVisible()
  const nav = vera.getByRole('navigation', { name: 'Primary' })
  await expect(nav.getByRole('link')).toHaveText(['Overview', 'Projects', 'Clusters', 'Nodes'])

  await nav.getByRole('link', { name: 'Projects' }).click()
  await expect(vera.getByRole('link', { name: 'New project' })).toBeHidden()
  await vera.getByRole('link', { name: project.name }).click()
  await expect(card(vera, 'Web')).toBeVisible()
  await expect(vera.getByRole('button', { name: 'Add service' })).toBeHidden()

  await card(vera, 'Web').getByRole('button', { name: 'Actions for Web' }).click()
  await expect(vera.getByRole('menuitem')).toHaveText(['Open', 'Releases', 'Metrics', 'Logs', 'Variables', 'Copy private address'])
  await vera.getByRole('menuitem', { name: 'Open' }).click()
  await expect(panel(vera, 'Web').getByRole('link', { name: 'Settings' })).toBeHidden()

  // The API refuses what the pages leave out
  for (const [method, path] of [
    ['DELETE', `/projects/${project.id}`],
    ['DELETE', `/services/${service.id}`],
    ['POST', `/services/${service.id}/variables/reveal`],
    ['GET', '/users'],
  ]) {
    expect((await context.request.fetch(`/api/v1${path}`, { method })).status(), `${method} ${path}`).toBe(403)
  }
  await context.close()
})
