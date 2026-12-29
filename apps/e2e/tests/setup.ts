import { controlPlaneAddress, docker, nodes, setupCode } from '../lab/lab.ts'
import { admin } from './people.ts'
import { clusterTime, expect, test } from './velrod.ts'

// A Velrod has one first admin, so there's no trying again
test.describe.configure({ retries: 0 })

test('sets up a new Velrod, and connects a cluster to it', async ({ page }) => {
  await test.step('the first admin, with the setup code', async () => {
    await page.goto('/projects')
    await expect(page.getByRole('heading', { name: 'Set up Velrod' })).toBeVisible()

    const code = page.getByRole('textbox', { name: 'Setup code' })
    await code.fill('NOTTHECODEVELRODPRINTED')
    await page.getByRole('button', { name: 'Continue' }).click()
    await expect(code).toHaveAccessibleDescription(/isn't the one Velrod printed/)

    await code.fill(await setupCode())
    await page.getByRole('button', { name: 'Continue' }).click()
    await page.getByRole('textbox', { name: 'Name' }).fill(admin.name)
    await page.getByRole('textbox', { name: 'Email' }).fill(admin.email)
    await page.getByLabel('Password', { exact: true }).fill(admin.password)
    await page.getByRole('button', { name: 'Create admin' }).click()

    await expect(page.getByRole('heading', { name: 'Overview', level: 1 })).toBeVisible()
    await page.context().storageState({ path: admin.storageState })
  })

  await test.step('a cluster over SSH, once its nodes know the key', async () => {
    await page.goto('/clusters')
    await page.getByRole('link', { name: 'Connect existing cluster' }).first().click()

    await page.getByRole('textbox', { name: 'Address' }).fill(await controlPlaneAddress())
    await page.getByRole('textbox', { name: 'SSH user' }).fill('root')
    await page.getByRole('button', { name: 'Read cluster' }).click()
    await expect(page.getByRole('alert')).toContainText("Couldn't read the cluster.")

    // What the page says to run on each node
    const command = await page.getByRole('region', { name: "Authorize Velrod's SSH key" }).getByRole('code').first().innerText()
    for (const node of Object.values(nodes)) await docker('exec', node, 'sh', '-c', command)
    await page.getByRole('button', { name: 'Read cluster' }).click()

    const settings = page.getByRole('region', { name: 'Settings' })
    const version = await docker('exec', nodes.controlPlane, 'cat', '/kind/version')
    await expect(settings).toContainText(version.replace('v', ''))
    await expect(settings).toContainText('Cilium')
    await expect(page.getByRole('row', { name: new RegExp(`${nodes.worker} Worker .* Ready`) })).toBeVisible()
    await page.getByRole('textbox', { name: 'Cluster name' }).fill('Harbor')
    await page.getByRole('button', { name: 'Next: Workers' }).click()
    // The workers' logins are filled in from what the control plane says of them
    for (const user of [0, 1]) await expect(page.getByRole('textbox', { name: 'SSH user' }).nth(user)).toHaveValue('root')
    await page.getByRole('button', { name: 'Next: Review' }).click()
    await page.getByRole('button', { name: 'Connect cluster' }).click()

    await expect(page.getByRole('heading', { name: 'Harbor', level: 1 })).toBeVisible()
    // Velrod's worker reads it once a minute
    await expect(page.getByText('3 of 3 ready')).toBeVisible(clusterTime)
  })
})
