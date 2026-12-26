import type { Page } from '@playwright/test'
import { card, clusterTime, confirm, expect, panel, podinfo, test } from './velrod.ts'

// Where the open service's panel says its port is open on the nodes
const address = (page: Page) => page.getByRole('region', { name: 'Open on every node' }).getByRole('link').first().getAttribute('href')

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

  await adding.getByRole('checkbox', { name: 'Keep its data in a volume' }).check()
  const folder = adding.getByRole('textbox', { name: 'Folder in the container' })
  await folder.fill('data')
  await adding.getByRole('button', { name: 'Add and deploy' }).click()
  await expect(folder).toHaveAccessibleDescription(/Enter a folder's full path/)
  await folder.fill('/data')
  await adding.getByRole('button', { name: 'Add and deploy' }).click()

  const files = panel(page, 'Files')
  const log = files.getByRole('log', { name: "v1's deploy log" })
  await expect(log).toContainText(/Made the volume Files data on .*worker/, clusterTime)
  await expect(log).toContainText('v1 is live', clusterTime)
  await files.getByRole('link', { name: 'Overview' }).click()
  const volumes = files.getByRole('region', { name: 'Volumes' })
  await expect(volumes).toContainText('Mounted at /data.')
  const kept = await store(page, 'Three crates of lemons')

  // A new replica of a new release has what the last one wrote
  await files.getByRole('link', { name: 'Settings' }).click()
  await expect(files.getByRole('spinbutton', { name: 'Replicas' })).toHaveAttribute('max', '1')
  await files.getByRole('textbox', { name: 'Image' }).fill(podinfo.image('6.9.4'))
  await files.getByRole('button', { name: 'Save settings' }).click()
  await expect(page.getByText('Deploying stops Files for a few seconds')).toBeVisible()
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

  // Another takes it, from the dialog on its Overview
  const archive = await api.addRunningService(project, 'Archive', 'Archive')
  await page.goto(`/projects/${project.id}?service=${archive.id}`)
  const archives = panel(page, 'Archive')
  await archives.getByRole('button', { name: 'Add volume' }).click()
  const add = page.getByRole('dialog', { name: 'Add a volume to Archive' })
  await expect(add.getByRole('textbox', { name: 'Folder in the container' })).toBeFocused()
  await add.getByRole('textbox', { name: 'Folder in the container' }).fill('/data')
  await add.getByRole('radio', { name: 'In a volume the project kept' }).check()
  await expect(add.getByRole('combobox', { name: 'Volume' })).toContainText('Files data')
  await add.getByRole('button', { name: 'Add volume' }).click()
  await expect(add).toBeHidden()
  await expect(archives.getByRole('region', { name: 'Volumes' })).toContainText('Mounted at /data from the next deploy on.')
  await page.getByRole('button', { name: 'Deploy changes' }).click()
  await expect(card(page, 'Archive')).toContainText('v2', clusterTime)
  await expect(card(page, 'Archive')).toContainText('Running', clusterTime)
  await stored(page, kept).toBe('Three crates of lemons')

  // And off it again, it goes for good, once its name is typed
  const row = archives.getByRole('region', { name: 'Volumes' }).getByRole('listitem')
  await row.getByRole('button', { name: 'Actions for Files data' }).click()
  await page.getByRole('menuitem', { name: 'Take off…' }).click()
  await confirm(page, 'Take Files data off Archive?', 'Take it off')
  await page.getByRole('button', { name: 'Deploy changes' }).click()
  // What runs still has it until then
  await expect(row).toContainText('Mounted at /data until v3 is live.')
  await expect(row).toContainText('Not mounted.', clusterTime)
  await row.getByRole('button', { name: 'Actions for Files data' }).click()
  await page.getByRole('menuitem', { name: 'Delete…' }).click()
  const deleting = page.getByRole('dialog', { name: 'Delete Files data?' })
  const name = deleting.getByRole('textbox', { name: 'Type "Files data" to delete it' })
  await name.fill('Files')
  await deleting.getByRole('button', { name: 'Delete volume' }).click()
  await expect(name).toHaveAccessibleDescription(/Type "Files data"/)
  await name.fill('Files data')
  await deleting.getByRole('button', { name: 'Delete volume' }).click()
  await expect(deleting).toBeHidden()
  await expect(archives.getByRole('region', { name: 'Volumes' })).toContainText('None:', clusterTime)
})
