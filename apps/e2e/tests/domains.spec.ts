import { confirm, expect, panel, test, unique } from './velrod.ts'

// Names no public DNS has, which the browser finds at the control plane's address, as a private network's own DNS has it
const controlPlane = process.env.VELROD_CONTROL_PLANE!
test.use({ launchOptions: { args: [`--host-resolver-rules=MAP *.velrod.test ${controlPlane}`] } })

test('lets public traffic in, and gives a service a domain with HTTPS', async ({ page, project, api }) => {
  // The nodes download what serves the traffic, which is most of it
  test.setTimeout(8 * 60_000)
  const service = await api.addRunningService(project, 'Web', 'Over HTTPS')

  await test.step('public traffic', async () => {
    await page.goto(`/clusters/${(await api.cluster()).id}/operations`)
    await page.getByRole('button', { name: 'Turn on' }).click()
    await page.getByRole('checkbox', { name: 'velrod-e2e-control-plane' }).check()
    await confirm(page, 'Let public traffic into Harbor?', 'Turn on')
    await expect(page.getByText('Comes in through velrod-e2e-control-plane and velrod-e2e-worker')).toBeVisible({ timeout: 6 * 60_000 })
  })

  const hostname = `${unique('shop').replace(' ', '-')}.velrod.test`
  await test.step('a domain', async () => {
    await page.goto(`/projects/${project.id}?service=${service.id}`)
    await panel(page, 'Web').getByRole('button', { name: 'Add domain' }).click()
    await page.getByRole('textbox', { name: 'Domain' }).fill(hostname)
    await page.getByRole('radio', { name: "The cluster's own authority" }).check()
    await confirm(page, 'Add a domain to Web', 'Add domain')

    const domains = panel(page, 'Web').getByRole('region', { name: 'Domains' })
    await expect(domains.getByText('Visitors reach it only while their own DNS has one.')).toBeVisible({ timeout: 60_000 })
    await expect(domains.getByRole('row', { name: new RegExp(`${hostname}.* A .*${controlPlane}`) })).toBeVisible()
  })

  await test.step('a visit, sent on to HTTPS', async () => {
    const visitor = await page.context().newPage()
    await expect(async () => {
      await visitor.goto(`http://${hostname}/healthz`)
      expect(visitor.url()).toBe(`https://${hostname}/healthz`)
      await expect(visitor.locator('body')).toContainText('OK', { timeout: 1_000 })
    }).toPass({ timeout: 60_000 })
    await visitor.close()
  })

  await test.step('removed', async () => {
    await panel(page, 'Web').getByRole('button', { name: `Actions for ${hostname}` }).click()
    await page.getByRole('menuitem', { name: 'Remove…' }).click()
    await confirm(page, `Remove ${hostname}?`, 'Remove domain')
    await expect(panel(page, 'Web').getByText(`Removed ${hostname}.`)).toBeVisible()
  })
})
