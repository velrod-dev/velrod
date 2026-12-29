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

  await page.getByRole('toolbar', { name: 'Canvas' }).getByRole('button', { name: 'Add' }).click()
  await page.getByRole('menuitem', { name: 'Image' }).click()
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
  await adding.getByRole('link', { name: 'Variables' }).click()
  await adding.getByRole('textbox', { name: 'Name of variable 1' }).fill('PODINFO_UI_MESSAGE')
  await adding.getByRole('textbox', { name: 'Value of PODINFO_UI_MESSAGE' }).fill('Open for business')
  await adding.getByRole('button', { name: 'Add service' }).click()

  // Nothing runs until the changes are deployed, and then its first release's log says how that went
  await expect(adding).toBeHidden()
  await expect(page.getByText('Added Web. It runs once you deploy the changes.')).toBeVisible()
  await expect(card(page, 'Web')).toContainText('Not deployed')
  await page.getByRole('region', { name: '1 change to deploy' }).getByRole('button', { name: 'Deploy changes' }).click()
  await card(page, 'Web').getByRole('link', { name: 'Web', exact: true }).click()
  const web = panel(page, 'Web')
  await web.getByRole('link', { name: 'Releases' }).click()
  await expect(web.getByRole('list', { name: 'Releases' }).getByText('Live')).toBeVisible(clusterTime)
  await web.getByRole('button', { name: 'Actions for v1' }).click()
  await page.getByRole('menuitem', { name: 'Logs' }).click()
  await expect(web.getByRole('log', { name: "v1's deploy log" })).toContainText('v1 is live')
  await expect(card(page, 'Web')).toContainText('Running')
  // What said it was on its way goes once it isn't
  await expect(page.getByText('Deploying Web.')).toBeHidden()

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
    const value = web.getByRole('textbox', { name: 'Value of PODINFO_UI_MESSAGE' })
    await expect(value).toHaveValue('')
    await web.getByRole('button', { name: 'Show values' }).click()
    await expect(value).toHaveValue('Winter hours')
    await value.fill('Summer hours')
    await web.getByRole('button', { name: 'Save' }).click()
    await expect(web.getByText('Saved and staged. Deploy to apply it.')).toBeVisible()
    await web.getByRole('link', { name: 'Settings' }).click()
    await web.getByRole('textbox', { name: 'Image' }).fill(podinfo.image('6.9.4'))
    await web.getByRole('button', { name: 'Save' }).click()
    await expect(web.getByText('Saved and staged. Deploy to apply it.')).toBeVisible()
    expect(await answer()).toMatchObject({ message: 'Winter hours', version: '6.9.3' })

    const staged = page.getByRole('region', { name: '2 changes to deploy' })
    await staged.getByRole('button', { name: 'Deploy changes' }).click()
    await expect.poll(answer, clusterTime).toMatchObject({ message: 'Summer hours', version: '6.9.4' })
    await expect(staged).toBeHidden()
  })

  await test.step('a pre-deploy command that fails, which stops the deploy', async () => {
    await expect(card(page, 'Web')).toContainText('Running')
    await web.getByRole('link', { name: 'Settings' }).click()
    await web.getByRole('textbox', { name: 'Pre-deploy command' }).fill('echo no such table; exit 3')
    await web.getByRole('button', { name: 'Save' }).click()
    await web.getByRole('link', { name: 'Releases' }).click()
    await page.getByRole('button', { name: 'Deploy changes' }).click()
    await expect(card(page, 'Web')).toContainText('v3 failed, v2 runs', clusterTime)
    await web.getByRole('link', { name: "See v3's logs" }).click()
    await expect(web.getByRole('log', { name: "v3's deploy log" })).toContainText('no such table')
    expect(await answer()).toMatchObject({ message: 'Summer hours' })
  })

  await test.step('back to the first release, and then the failed one deleted', async () => {
    await web.getByRole('link', { name: 'Releases' }).click()
    await web.getByRole('button', { name: 'Roll back to v1' }).click()
    await confirm(page, 'Roll back to v1?', 'Roll back to v1')
    await expect.poll(answer, clusterTime).toMatchObject({ message: 'Winter hours', version: '6.9.3' })
    const releases = web.getByRole('list', { name: 'Releases' }).getByRole('listitem')
    await expect(releases).toContainText(['Live', 'Failed', 'Replaced', 'Replaced'])
    await expect(web.getByText(/^Deploying v4 of Web/)).toBeHidden()
    await web.getByRole('button', { name: 'Actions for v4' }).click()
    // The live one stays, which its menu says
    await expect(page.getByRole('menuitem')).toHaveText(['Logs', 'Redeploy', 'Restart', 'Delete…Live'])
    await expect(page.getByRole('menuitem', { name: 'Delete…' })).toBeDisabled()
    await page.getByRole('menuitem', { name: 'Restart' }).click()
    await expect(web.getByText('Restarting Web: new replicas take over as each is ready.')).toBeVisible()
    await web.getByRole('button', { name: 'Actions for v3' }).click()
    await page.getByRole('menuitem', { name: 'Delete…' }).click()
    await confirm(page, 'Delete v3?', 'Delete v3')
    await expect(releases).toContainText(['v4', 'v2', 'v1'])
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
  // What it lists goes one by one, or all at once
  const entries = activity.getByRole('listitem')
  await expect(entries).toHaveCount(3)
  await activity.getByRole('button', { name: /^Delete "Stopped"/ }).click()
  await confirm(page, 'Delete "Stopped"?', 'Delete entry')
  await expect(entries).toHaveCount(2)
  await expect(entries.filter({ hasText: 'Stopped' })).toHaveCount(0)
  await activity.getByRole('button', { name: 'Clear all…' }).click()
  await confirm(page, "Clear Web's activity?", 'Clear all')
  await expect(activity).toContainText('Nothing yet.')

  await web.getByRole('link', { name: 'Logs' }).click()
  await expect(web.getByRole('log', { name: "Web's logs" })).toContainText('Starting podinfo')
})
