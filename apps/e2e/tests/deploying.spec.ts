import { answerAt, card, confirm, expect, open, panel, podinfo, podinfoPort, test, unique } from './velrod.ts'

test('makes a project, and deploys a service to it from an image', async ({ page, request }) => {
  const name = unique('Store')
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
  await image.fill(podinfo('6.9.3'))
  await expect(adding.getByText('It runs as user app.').first()).toBeVisible()

  await adding.getByRole('button', { name: 'Add port' }).click()
  await adding.getByRole('spinbutton', { name: 'Port 1' }).fill(String(podinfoPort))
  await adding.getByRole('checkbox', { name: `Open port ${podinfoPort} on every node's address too` }).check()
  await adding.getByRole('textbox', { name: 'Health check' }).fill('/healthz')
  await adding.getByRole('textbox', { name: 'Variables' }).fill('PODINFO_UI_MESSAGE=Open for business')
  await adding.getByRole('button', { name: 'Add and deploy' }).click()

  // On to its first release, whose log follows the deploy to its end
  const web = panel(page, 'Web')
  await expect(web.getByRole('list', { name: 'Releases' }).getByText('Live')).toBeVisible({ timeout: 90_000 })
  await expect(web.getByRole('log', { name: "v1's deploy log" })).toContainText('v1 is live')
  await expect(card(page, 'Web')).toContainText('Running')

  await web.getByRole('link', { name: 'Overview' }).click()
  const address = await web.getByRole('region', { name: 'Open on every node' }).getByRole('link').first().getAttribute('href')
  await expect.poll(() => answerAt(request, address!)).toMatchObject({ message: 'Open for business', version: '6.9.3' })

  // Then the project goes, with its namespace
  await page.getByRole('navigation', { name: 'Project' }).getByRole('link', { name: 'Settings' }).click()
  await page.getByRole('button', { name: 'Delete project…' }).click()
  await confirm(page, `Delete ${name}?`, `Delete ${name}`)
  await expect(page.getByText(`Deleted ${name}.`)).toBeVisible({ timeout: 90_000 })
})

test('ships changes together, stays on what runs when a deploy fails, and goes back to an earlier release', async ({
  page,
  project,
  api,
  request,
}) => {
  // Four deploys
  test.slow()
  const service = await api.addRunningService(project, 'Web', 'Winter hours')
  const address = () => page.getByRole('region', { name: 'Open on every node' }).getByRole('link').first().getAttribute('href')
  await page.goto(`/projects/${project.id}`)
  await card(page, 'Web').getByRole('link', { name: 'Web', exact: true }).click()
  const at = (await address())!
  await expect.poll(() => answerAt(request, at)).toMatchObject({ message: 'Winter hours' })

  await test.step('a new image and a variable, staged and then shipped', async () => {
    const web = await open(page, 'Web', 'Variables')
    await web.getByRole('button', { name: 'Edit variables' }).click()
    await expect(web.getByRole('textbox', { name: 'Variables' })).toHaveValue(/PODINFO_UI_MESSAGE=.*Winter hours/)
    await web.getByRole('textbox', { name: 'Variables' }).fill('PODINFO_UI_MESSAGE=Summer hours')
    await web.getByRole('button', { name: 'Save variables' }).click()
    await web.getByRole('link', { name: 'Settings' }).click()
    await web.getByRole('textbox', { name: 'Image' }).fill(podinfo('6.9.4'))
    await web.getByRole('button', { name: 'Save settings' }).click()
    await expect(web.getByText('Saved. Deploy the changes for its replicas to get them.')).toBeVisible()
    expect(await answerAt(request, at)).toMatchObject({ message: 'Winter hours', version: '6.9.3' })

    const staged = page.getByRole('region', { name: "Web has changes that aren't deployed" })
    await staged.getByRole('button', { name: 'Deploy changes' }).click()
    await expect.poll(() => answerAt(request, at), { timeout: 90_000 }).toMatchObject({ message: 'Summer hours', version: '6.9.4' })
    await expect(staged).toBeHidden()
  })

  await test.step('a pre-deploy command that fails, which stops the deploy', async () => {
    const web = await open(page, 'Web', 'Settings')
    await expect(card(page, 'Web')).toContainText('Running')
    await web.getByRole('textbox', { name: 'Pre-deploy command' }).fill('echo no such table; exit 3')
    await web.getByRole('button', { name: 'Save settings' }).click()
    await web.getByRole('link', { name: 'Releases' }).click()
    await web.getByRole('button', { name: 'Deploy changes' }).click()
    await expect(card(page, 'Web')).toContainText('v3 failed, v2 runs', { timeout: 60_000 })
    await expect(web.getByRole('log', { name: "v3's deploy log" })).toContainText('no such table')
    expect(await answerAt(request, at)).toMatchObject({ message: 'Summer hours' })
  })

  await test.step('the first release again', async () => {
    await panel(page, 'Web').getByRole('button', { name: 'Deploy v1 again' }).click()
    await expect.poll(() => answerAt(request, at), { timeout: 90_000 }).toMatchObject({ message: 'Winter hours', version: '6.9.3' })
    await expect.poll(async () => (await api.releases(service.id)).map((r) => r.status)).toEqual(['live', 'failed', 'replaced', 'replaced'])
  })
})

test('stops a service, starts it again, and shows what it prints', async ({ page, project, api, request }) => {
  const service = await api.addRunningService(project, 'Web', 'Hello')
  await page.goto(`/projects/${project.id}?service=${service.id}`)
  const web = panel(page, 'Web')
  const address = (await web.getByRole('region', { name: 'Open on every node' }).getByRole('link').first().getAttribute('href'))!

  await web.getByRole('button', { name: 'Stop…' }).click()
  await confirm(page, 'Stop Web?', 'Stop Web')
  await expect(card(page, 'Web')).toContainText('Stopped')
  await expect.poll(() => answerAt(request, address), { timeout: 60_000 }).toBeUndefined()

  await web.getByRole('button', { name: 'Start' }).click()
  await expect(card(page, 'Web')).toContainText('1 of 1 replicas ready', { timeout: 60_000 })
  await expect.poll(() => answerAt(request, address)).toMatchObject({ message: 'Hello' })
  const activity = web.getByRole('region', { name: 'Activity' })
  await expect(activity).toContainText(/started/i)
  await expect(activity).toContainText('by Ada Admin')

  await web.getByRole('link', { name: 'Logs' }).click()
  await expect(web.getByRole('log', { name: "Web's logs" })).toContainText('Starting podinfo')
})
