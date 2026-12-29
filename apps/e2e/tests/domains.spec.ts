import { controlPlaneAddress, nodes } from '../lab/lab.ts'
import { clusterTime, confirm, expect, panel, test, unique } from './velrod.ts'

// A cluster's public traffic is turned on once, so there's no trying again
test.describe.configure({ retries: 0 })

// Names no public DNS has, which the browser finds at the control plane's address, as a private network's own DNS has it
test.use({
  launchOptions: async ({ launchOptions }, use) =>
    use({ ...launchOptions, args: [`--host-resolver-rules=MAP *.velrod.test ${await controlPlaneAddress()}`] }),
})

test('lets public traffic in, and gives a service a domain with HTTPS', async ({ page, project, api }) => {
  // The nodes download what serves the traffic, which is most of it
  test.setTimeout(8 * 60_000)
  const service = await api.addRunningService(project, 'Web', 'Over HTTPS')

  await test.step('public traffic', async () => {
    const cluster = await api.cluster()
    await page.goto(`/clusters/${cluster.id}/operations`)
    await page.getByRole('button', { name: 'Turn on' }).click()
    await page.getByRole('checkbox', { name: nodes.controlPlane }).check()
    await confirm(page, `Let public traffic into ${cluster.name}?`, 'Turn on')
    await expect(page.getByText(`Comes in through ${nodes.controlPlane}, ${nodes.worker} and ${nodes.spare}`)).toBeVisible({ timeout: 6 * 60_000 })
  })

  const hostname = `${unique('shop')}.velrod.test`
  const web = panel(page, 'Web')
  await test.step('a domain', async () => {
    await page.goto(`/projects/${project.id}?service=${service.id}`)
    await web.getByRole('button', { name: 'Add domain' }).click()
    await page.getByRole('textbox', { name: 'Domain' }).fill(hostname)
    await page.getByRole('radio', { name: "The cluster's own authority" }).check()
    await confirm(page, 'Add a domain to Web', 'Add domain')

    const domains = web.getByRole('region', { name: 'Domains' })
    await expect(domains.getByText('Visitors reach it only while their own DNS has one.')).toBeVisible(clusterTime)
    await expect(domains.getByRole('row', { name: new RegExp(`${hostname}.* A .*${await controlPlaneAddress()}`) })).toBeVisible()
  })

  await test.step('a visit, sent on to HTTPS', async () => {
    const visitor = await page.context().newPage()
    await expect(async () => {
      await visitor.goto(`http://${hostname}/healthz`)
      expect(visitor.url()).toBe(`https://${hostname}/healthz`)
      await expect(visitor.locator('body')).toContainText('OK', { timeout: 1_000 })
    }).toPass(clusterTime)
    await visitor.close()
  })

  await test.step('removed', async () => {
    await web.getByRole('button', { name: `Actions for ${hostname}` }).click()
    await page.getByRole('menuitem', { name: 'Remove…' }).click()
    await confirm(page, `Remove ${hostname}?`, 'Remove domain')
    await expect(web.getByText(`Removed ${hostname}.`)).toBeVisible()
  })
})
