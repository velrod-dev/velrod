import type { Page } from '@playwright/test'
import { docker, nodes } from '../lab/lab.ts'
import { address, card, clusterTime, confirm, expect, panel, podinfo, test } from './velrod.ts'

// Has podinfo keep something in its folder, and returns what it keeps it as
async function store(page: Page, text: string) {
  const res = await page.request.post(`${await address(page)}/store`, { data: text })
  expect(res.status()).toBe(202)
  return (await res.json()).hash as string
}

// What podinfo kept, once it answers, or what it answers instead
const stored = (page: Page, hash: string) =>
  expect.poll(async () => {
    const res = await page.request.get(`${await address(page)}/store/${hash}`, { timeout: 5_000 }).catch(() => undefined)
    return res?.ok() ? res.text() : res?.status()
  }, clusterTime)

test("keeps a service's data through deploys, and once it's deleted, for another to take", async ({ page, project, api }) => {
  // Four deploys
  test.slow()
  await page.goto(`/projects/${project.id}?add=image`)
  const adding = panel(page, 'Add a service')
  await adding.getByRole('textbox', { name: 'Name', exact: true }).fill('Files')
  await adding.getByRole('textbox', { name: 'Image' }).fill(podinfo.image('6.9.3'))
  await expect(adding.getByText('It runs as user app.').first()).toBeVisible()
  await adding.getByRole('button', { name: 'Add port' }).click()
  await adding.getByRole('spinbutton', { name: 'Port 1' }).fill(String(podinfo.port))
  await adding.getByRole('checkbox', { name: `Open port ${podinfo.port} on every node's address too` }).check()

  await adding.getByRole('link', { name: 'Volumes' }).click()
  await adding.getByRole('checkbox', { name: 'Keep its data in a volume' }).check()
  const folder = adding.getByRole('textbox', { name: 'Mount path' })
  await folder.fill('data')
  await adding.getByRole('button', { name: 'Add service' }).click()
  await expect(folder).toHaveAccessibleDescription(/Enter a folder's full path/)
  await folder.fill('/data')
  await adding.getByRole('button', { name: 'Add service' }).click()

  // It hangs below the service's card from then on
  await expect(page.getByRole('list', { name: "Files's volumes" }).getByRole('link', { name: 'Files data' })).toBeVisible()
  await page.getByRole('button', { name: 'Deploy changes' }).click()
  await card(page, 'Files').getByRole('link', { name: 'Files', exact: true }).click()
  const files = panel(page, 'Files')
  await files.getByRole('link', { name: 'Logs' }).click()
  await files.getByRole('combobox', { name: 'Show' }).selectOption({ index: 1 })
  const log = files.getByRole('log', { name: "v1's deploy log" })
  await expect(log).toContainText(/Made the volume Files data on .*worker/, clusterTime)
  await expect(log).toContainText('v1 is live', clusterTime)
  await files.getByRole('link', { name: 'Volumes' }).click()
  await expect(files.getByRole('region', { name: 'Files data' })).toContainText('Mounted at /data.')
  // What it holds of its node's disk is read once it's deployed, and drawn from then on, for a week at most
  const space = files.getByRole('region', { name: 'Disk space' })
  await expect(space).toContainText(/\d\sKiB of [\d.,]+\s[GT]iB/, clusterTime)
  await expect(space.getByRole('figure', { name: "Files data's disk space" })).toBeVisible()
  const range = space.getByRole('combobox', { name: 'Time range' })
  await expect(range.getByRole('option')).toHaveText(['Last hour', 'Last 6 hours', 'Last 24 hours', 'Last 7 days'])
  await range.selectOption('Last 7 days')
  // A new one's line covers the whole range all the same
  await expect(space).toContainText('No change in the last 7 days')
  await expect(space).not.toContainText('No readings')
  await files.getByRole('link', { name: 'Overview' }).click()
  const kept = await store(page, 'Three crates of lemons')

  // A new replica of a new release has what the last one wrote
  await files.getByRole('link', { name: 'Settings' }).click()
  await expect(files.getByRole('spinbutton', { name: 'Replicas' })).toHaveAttribute('max', '1')
  await files.getByRole('textbox', { name: 'Image' }).fill(podinfo.image('6.9.4'))
  await files.getByRole('button', { name: 'Save' }).click()
  await expect(page.getByRole('region', { name: '1 change to deploy' })).toContainText('Deploying stops Files for a few seconds')
  await page.getByRole('button', { name: 'Deploy changes' }).click()
  await expect(card(page, 'Files')).toContainText('v2', clusterTime)
  await expect(card(page, 'Files')).toContainText('Running', clusterTime)
  await files.getByRole('link', { name: 'Overview' }).click()
  await stored(page, kept).toBe('Three crates of lemons')

  // Deleted, the service leaves it to the project
  await files.getByRole('link', { name: 'Settings' }).click()
  await files.getByRole('button', { name: 'Delete Files…' }).click()
  const asking = page.getByRole('dialog', { name: 'Delete Files?' })
  await expect(asking.getByRole('radio', { name: 'Keep it' })).toBeChecked()
  // Taking its data too asks for its name
  await asking.getByRole('radio', { name: 'Delete it too' }).check()
  const itsName = asking.getByRole('textbox', { name: 'Type "Files" to delete it' })
  await asking.getByRole('button', { name: 'Delete Files' }).click()
  await expect(itsName).toHaveAccessibleDescription(/Type "Files"/)
  await asking.getByRole('radio', { name: 'Keep it' }).check()
  await expect(itsName).toBeHidden()
  await confirm(page, 'Delete Files?', 'Delete Files')
  await expect(card(page, 'Files')).toBeHidden(clusterTime)
  await page.getByRole('navigation', { name: 'Project' }).getByRole('link', { name: 'Settings' }).click()
  const inProject = page.getByRole('region', { name: 'Volumes' })
  await expect(inProject).toContainText('Kept from a service that was deleted')

  // Another takes it, from its card's menu
  const archive = await api.addRunningService(project, 'Archive', 'Archive')
  await page.goto(`/projects/${project.id}?service=${archive.id}&tab=volumes`)
  const archives = panel(page, 'Archive')
  await card(page, 'Archive').click({ button: 'right', position: { x: 60, y: 130 } })
  await page.getByRole('menuitem', { name: 'Add volume…' }).click()
  const add = page.getByRole('dialog', { name: 'Add a volume to Archive' })
  await expect(add.getByRole('textbox', { name: 'Mount path' })).toBeFocused()
  await add.getByRole('textbox', { name: 'Mount path' }).fill('/data')
  await add.getByRole('radio', { name: 'In a volume the project kept' }).check()
  await expect(add.getByRole('combobox', { name: 'Volume' })).toContainText('Files data')
  await add.getByRole('button', { name: 'Add volume' }).click()
  await expect(add).toBeHidden()
  const volume = archives.getByRole('region', { name: 'Files data' })
  await expect(volume).toContainText('Mounted at /data from the next deploy on.')
  await page.getByRole('button', { name: 'Deploy changes' }).click()
  await expect(card(page, 'Archive')).toContainText('v2', clusterTime)
  await expect(card(page, 'Archive')).toContainText('Running', clusterTime)
  await archives.getByRole('link', { name: 'Overview' }).click()
  await stored(page, kept).toBe('Three crates of lemons')

  // Its overview leads to the volume, whose path is changed where it shows
  await archives.getByRole('link', { name: 'Files data' }).click()
  await expect(volume.getByRole('button', { name: 'Delete volume…' })).toBeHidden()
  const path = volume.getByRole('textbox', { name: 'Mount path' })
  await path.fill('/dev/data')
  await volume.getByRole('button', { name: 'Save' }).click()
  await expect(path).toHaveAccessibleDescription(/The mount path can't be in \/dev/)
  await path.fill('/srv')
  await volume.getByRole('button', { name: 'Save' }).click()
  await expect(volume).toContainText('Mounted at /data until the next deploy, then at /srv.')
  await path.fill('/data')
  await volume.getByRole('button', { name: 'Save' }).click()
  await expect(volume).toContainText('Mounted at /data.')

  // And off it again, it goes for good, once its name is typed
  await volume.getByRole('button', { name: 'Detach…' }).click()
  await confirm(page, 'Detach Files data from Archive?', 'Detach')
  await page.getByRole('button', { name: 'Deploy changes' }).click()
  // What runs still has it until then
  await expect(volume).toContainText('Mounted at /data until v3 is live.')
  await expect(volume).toContainText('Not mounted.', clusterTime)
  await volume.getByRole('button', { name: 'Delete volume…' }).click()
  const deleting = page.getByRole('dialog', { name: 'Delete Files data?' })
  const name = deleting.getByRole('textbox', { name: 'Type "Files data" to delete it' })
  await name.fill('Files')
  await deleting.getByRole('button', { name: 'Delete volume' }).click()
  await expect(name).toHaveAccessibleDescription(/Type "Files data"/)
  await name.fill('Files data')
  await deleting.getByRole('button', { name: 'Delete volume' }).click()
  await expect(deleting).toBeHidden()
  await expect(volume).toBeHidden(clusterTime)
  await expect(archives.getByText('No volumes yet.')).toBeVisible()
})

test('moves a service with its data to another node', async ({ page, project, api }) => {
  // Two deploys, one of which copies it
  test.slow()
  const service = await api.addDraft(project, 'Files', undefined, [{ path: '/data' }])
  await page.goto(`/projects/${project.id}?service=${service.id}&tab=volumes`)
  const files = panel(page, 'Files')
  const volume = files.getByRole('region', { name: 'Files data' })
  await expect(volume).toContainText('Not placed yet')
  await page.getByRole('button', { name: 'Deploy changes' }).click()
  await expect(card(page, 'Files')).toContainText('Running', clusterTime)
  // Its address is on its overview
  await files.getByRole('link', { name: 'Overview' }).click()
  const kept = await store(page, 'Nine jars of honey')
  await files.getByRole('link', { name: 'Volumes' }).click()
  const from = await volume.getByRole('link', { name: /worker/ }).innerText()
  const to = from === nodes.worker ? nodes.spare : nodes.worker

  // It's the service that moves, in its settings. Only a node that can run it is offered, and nothing moves until it's deployed
  await volume.getByRole('link', { name: 'Move the service in Settings' }).click()
  const place = files.getByRole('region', { name: 'Node' })
  await expect(place).toBeInViewport()
  await expect(place.getByRole('link', { name: from })).toBeVisible()
  const ask = async () => {
    await place.getByRole('button', { name: 'Move to another node…' }).click()
    const asking = page.getByRole('dialog', { name: 'Move Files to another node' })
    const node = asking.getByRole('combobox', { name: 'Node' })
    await expect(node.getByRole('option', { name: `${nodes.controlPlane}, which takes no workloads` })).toBeDisabled()
    await expect(node.locator('option:checked')).toContainText(to)
    await asking.getByRole('button', { name: 'Save' }).click()
    await expect(place).toContainText(`Moves to ${to} on the next deploy.`)
    await expect(place.getByRole('heading', { name: 'Node' })).toBeFocused()
  }
  await ask()
  await place.getByRole('button', { name: 'Discard…' }).click()
  await confirm(page, 'Discard the change to Node?', 'Discard change')
  await expect(place.getByRole('button', { name: 'Move to another node…' })).toBeVisible()
  await ask()
  const staged = page.getByRole('region', { name: '1 change to deploy' })
  await expect(staged).toContainText(`Deploying stops Files until its data is copied to ${to}.`)
  await staged.getByRole('button', { name: 'Deploy changes' }).click()

  await expect(place.getByRole('link', { name: to, exact: true })).toBeVisible(clusterTime)
  await expect(card(page, 'Files')).toContainText('v2', clusterTime)
  await expect(card(page, 'Files')).toContainText('Running', clusterTime)
  await files.getByRole('link', { name: 'Overview' }).click()
  await stored(page, kept).toBe('Nine jars of honey')
  // It can still write there, as who it did before
  await stored(page, await store(page, 'And a tenth')).toBe('And a tenth')
  await expect(files.getByRole('region', { name: 'Activity' })).toContainText(`Deployed v2. Its data is on ${to} now.`)
  // What it left is deleted
  const [{ volumes }] = await api.services(project)
  const folder = `/var/lib/velrod/volumes/${volumes[0].id}`
  await docker('exec', to, 'test', '-d', folder)
  await expect.poll(() => docker('exec', from, 'sh', '-c', `test -d ${folder} && echo there || echo gone`), clusterTime).toBe('gone')
})
