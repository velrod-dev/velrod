import type { Page } from '@playwright/test'
import { admin } from './people.ts'
import { card, clusterTime, confirm, expect, panel, podinfo, test, unique } from './velrod.ts'

// Asks podinfo about itself where the service's panel says it's open, and gets nothing when nothing answers there
async function answers(page: Page) {
  const address = await page.getByRole('region', { name: 'Open on every node' }).getByRole('link').first().getAttribute('href')
  return async () => {
    const res = await page.request.get(`${address}/api/info`, { timeout: 5_000 }).catch(() => undefined)
    return res?.ok() ? res.json() : undefined
  }
}

test('makes a project, and deploys a service to it from an image', async ({ page }) => {
  const name = unique('Corner store')
  await page.goto('/projects/new')
  await page.getByRole('textbox', { name: 'Name', exact: true }).fill(name)
  await expect(page.getByRole('textbox', { name: 'Namespace' })).toHaveValue(`${name.toLowerCase().replace(' ', '-')}-production`)
  await page.getByRole('button', { name: 'Create project' }).click()
  await expect(page.getByRole('heading', { name, level: 1 })).toBeVisible()

  await page.getByRole('toolbar', { name: 'Canvas' }).getByRole('button', { name: 'Add service' }).click()
  const adding = panel(page, 'Add a service')
  await adding.getByRole('textbox', { name: 'Name', exact: true }).fill('Web')
  const image = adding.getByRole('textbox', { name: 'Image' })
  await image.fill('ghcr.io/stefanprodan/podinfo:no-such-tag')
  await image.blur()
  await expect(image).toHaveAccessibleDescription(/no-such-tag/)
  await image.fill(podinfo.image('6.9.3'))
  await expect(adding.getByText('It runs as user app.').first()).toBeVisible()

  await adding.getByRole('button', { name: 'Add port' }).click()
  await adding.getByRole('spinbutton', { name: 'Port 1' }).fill(String(podinfo.port))
  await adding.getByRole('checkbox', { name: `Open port ${podinfo.port} on every node's address too` }).check()
  await adding.getByRole('textbox', { name: 'Health check' }).fill('/healthz')
  await adding.getByRole('textbox', { name: 'Variables' }).fill('PODINFO_UI_MESSAGE=Open for business')
  await adding.getByRole('button', { name: 'Add and deploy' }).click()

  // On to its first release, whose log follows the deploy to its end
  const web = panel(page, 'Web')
  await expect(web.getByRole('list', { name: 'Releases' }).getByText('Live')).toBeVisible(clusterTime)
  await expect(web.getByRole('log', { name: "v1's deploy log" })).toContainText('v1 is live')
  await expect(card(page, 'Web')).toContainText('Running')

  await web.getByRole('link', { name: 'Overview' }).click()
  await expect.poll(await answers(page), clusterTime).toMatchObject({ message: 'Open for business', version: '6.9.3' })

  // Then the project goes, with its namespace
  await page.getByRole('navigation', { name: 'Project' }).getByRole('link', { name: 'Settings' }).click()
  await page.getByRole('button', { name: 'Delete project…' }).click()
  await confirm(page, `Delete ${name}?`, `Delete ${name}`)
  await expect(page.getByText(`Deleted ${name}.`)).toBeVisible(clusterTime)
})

test('ships changes together, stays on what runs when a deploy fails, and goes back to an earlier release', async ({ page, project, api }) => {
  // Four deploys
  test.slow()
  const service = await api.addRunningService(project, 'Web', 'Winter hours')
  await page.goto(`/projects/${project.id}?service=${service.id}`)
  const web = panel(page, 'Web')
  const answer = await answers(page)
  await expect.poll(answer, clusterTime).toMatchObject({ message: 'Winter hours' })

  await test.step('a new image and a variable, staged and then shipped', async () => {
    await web.getByRole('link', { name: 'Variables', exact: true }).click()
    await web.getByRole('button', { name: 'Edit variables' }).click()
    await expect(web.getByRole('textbox', { name: 'Variables' })).toHaveValue(/PODINFO_UI_MESSAGE=.*Winter hours/)
    await web.getByRole('textbox', { name: 'Variables' }).fill('PODINFO_UI_MESSAGE=Summer hours')
    await web.getByRole('button', { name: 'Save variables' }).click()
    await web.getByRole('link', { name: 'Settings' }).click()
    await web.getByRole('textbox', { name: 'Image' }).fill(podinfo.image('6.9.4'))
    await web.getByRole('button', { name: 'Save settings' }).click()
    await expect(web.getByText('Saved. Deploy the changes for its replicas to get them.')).toBeVisible()
    expect(await answer()).toMatchObject({ message: 'Winter hours', version: '6.9.3' })

    const staged = page.getByRole('region', { name: "Web has changes that aren't deployed" })
    await staged.getByRole('button', { name: 'Deploy changes' }).click()
    await expect.poll(answer, clusterTime).toMatchObject({ message: 'Summer hours', version: '6.9.4' })
    await expect(staged).toBeHidden()
  })

  await test.step('a pre-deploy command that fails, which stops the deploy', async () => {
    await expect(card(page, 'Web')).toContainText('Running')
    await web.getByRole('link', { name: 'Settings' }).click()
    await web.getByRole('textbox', { name: 'Pre-deploy command' }).fill('echo no such table; exit 3')
    await web.getByRole('button', { name: 'Save settings' }).click()
    await web.getByRole('link', { name: 'Releases' }).click()
    await web.getByRole('button', { name: 'Deploy changes' }).click()
    await expect(card(page, 'Web')).toContainText('v3 failed, v2 runs', clusterTime)
    await expect(web.getByRole('log', { name: "v3's deploy log" })).toContainText('no such table')
    expect(await answer()).toMatchObject({ message: 'Summer hours' })
  })

  await test.step('the first release again', async () => {
    await web.getByRole('button', { name: 'Deploy v1 again' }).click()
    await expect.poll(answer, clusterTime).toMatchObject({ message: 'Winter hours', version: '6.9.3' })
    const releases = web.getByRole('list', { name: 'Releases' }).getByRole('listitem')
    await expect(releases).toContainText(['Live', 'Failed', 'Replaced', 'Replaced'])
  })
})

test('stops a service, starts it again, and shows what it prints', async ({ page, project, api }) => {
  const service = await api.addRunningService(project, 'Web', 'Hello')
  await page.goto(`/projects/${project.id}?service=${service.id}`)
  const web = panel(page, 'Web')
  const answer = await answers(page)

  await web.getByRole('button', { name: 'Stop…' }).click()
  await confirm(page, 'Stop Web?', 'Stop Web')
  await expect(card(page, 'Web')).toContainText('Stopped')
  await expect.poll(answer, clusterTime).toBeUndefined()

  await web.getByRole('button', { name: 'Start' }).click()
  await expect(card(page, 'Web')).toContainText('1 of 1 replicas ready', clusterTime)
  await expect.poll(answer, clusterTime).toMatchObject({ message: 'Hello' })
  const activity = web.getByRole('region', { name: 'Activity' })
  await expect(activity).toContainText(/started/i)
  await expect(activity).toContainText(`by ${admin.name}`)

  await web.getByRole('link', { name: 'Logs' }).click()
  await expect(web.getByRole('log', { name: "Web's logs" })).toContainText('Starting podinfo')
})
