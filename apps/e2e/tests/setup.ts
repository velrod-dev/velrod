import { execFileSync } from 'node:child_process'
import { admin, signedIn } from './people.ts'
import { expect, test } from './velrod.ts'

// What a new Velrod asks of whoever installs it, in order
test.describe.configure({ mode: 'serial' })

test('the first admin sets Velrod up with its setup code', async ({ page }) => {
  await page.goto('/projects')
  await expect(page.getByRole('heading', { name: 'Set up Velrod' })).toBeVisible()

  await page.getByRole('textbox', { name: 'Setup code' }).fill('NOTTHECODEVELRODPRINTED')
  await page.getByRole('button', { name: 'Continue' }).click()
  await expect(page.getByRole('textbox', { name: 'Setup code' })).toHaveAccessibleDescription(/isn't the one Velrod printed/)

  await page.getByRole('textbox', { name: 'Setup code' }).fill(process.env.VELROD_SETUP_CODE!)
  await page.getByRole('button', { name: 'Continue' }).click()
  await page.getByRole('textbox', { name: 'Name' }).fill(admin.name)
  await page.getByRole('textbox', { name: 'Email' }).fill(admin.email)
  await page.getByLabel('Password', { exact: true }).fill(admin.password)
  await page.getByRole('button', { name: 'Create admin' }).click()

  await expect(page.getByRole('heading', { name: 'Overview', level: 1 })).toBeVisible()
  await page.context().storageState({ path: signedIn.admin })
})

test.describe('as that admin', () => {
  test.use({ storageState: signedIn.admin })

  test('connects a cluster over SSH, once its nodes know the key', async ({ page }) => {
    await page.goto('/clusters')
    await page.getByRole('link', { name: 'Connect existing cluster' }).first().click()

    await page.getByRole('textbox', { name: 'Address' }).fill(process.env.VELROD_CONTROL_PLANE!)
    await page.getByRole('textbox', { name: 'SSH user' }).fill('root')
    await page.getByRole('button', { name: 'Read cluster' }).click()
    await expect(page.getByRole('alert')).toContainText("Couldn't read the cluster.")

    // What the page says to run on each node
    const command = await page.getByRole('region', { name: "Authorize Velrod's SSH key" }).getByRole('code').first().innerText()
    for (const node of ['velrod-e2e-control-plane', 'velrod-e2e-worker']) execFileSync('docker', ['exec', node, 'sh', '-c', command])
    await page.getByRole('button', { name: 'Read cluster' }).click()

    const settings = page.getByRole('region', { name: 'Settings' })
    await expect(settings).toContainText('1.37.0')
    await expect(settings).toContainText('Cilium')
    await expect(page.getByRole('row', { name: /velrod-e2e-worker Worker .* Ready/ })).toBeVisible()
    await page.getByRole('textbox', { name: 'Cluster name' }).fill('Harbor')
    await page.getByRole('button', { name: 'Next: Workers' }).click()
    // The worker's login is filled in from what the control plane says of it
    await expect(page.getByRole('textbox', { name: 'SSH user' })).toHaveValue('root')
    await page.getByRole('button', { name: 'Next: Review' }).click()
    await page.getByRole('button', { name: 'Connect cluster' }).click()

    await expect(page.getByRole('heading', { name: 'Harbor', level: 1 })).toBeVisible()
    // Velrod's worker reads it once a minute
    await expect(page.getByText('2 of 2 ready')).toBeVisible({ timeout: 90_000 })
  })
})
