import { readFile } from 'node:fs/promises'
import { connect as openSocket } from 'node:net'
import { connect } from 'node:tls'
import { card, clusterTime, confirm, expect, panel, test } from './velrod.ts'

// What a Redis answers to commands, a line each, over TLS checked by the authority, or without it
const ask = (url: URL, commands: string[], authority?: string) =>
  new Promise<string>((resolve, reject) => {
    const at = { host: url.hostname, port: Number(url.port) }
    const socket = authority ? connect({ ...at, ca: authority }) : openSocket(at)
    let said = ''
    socket.setTimeout(10_000, () => socket.destroy(new Error(`no answer, after ${said}`)))
    socket.on('data', (data) => (said += data))
    socket.on('error', reject)
    socket.on('close', () => resolve(said.trim().split('\r\n').join(' ')))
    socket.write([`AUTH ${url.username} ${url.password}`, ...commands, 'QUIT', ''].join('\r\n'))
  })

test('adds a database an app uses, and reaches it from outside', async ({ page, project, api }) => {
  // Three deploys
  test.slow()
  const app = await api.addDraft(project, 'App')
  await page.goto(`/projects/${project.id}`)

  // Closing the dialog goes back to the button whose menu opened it
  await page.getByRole('button', { name: 'Add', exact: true }).press('Enter')
  await page.getByRole('menuitem', { name: 'Database' }).press('Enter')
  await expect(page.getByRole('dialog', { name: 'Add a database' }).getByRole('radio', { name: 'PostgreSQL' })).toBeFocused()
  await page.keyboard.press('Escape')
  await expect(page.getByRole('button', { name: 'Add', exact: true })).toBeFocused()

  // From a right-click on the canvas, with the most used one picked and named
  await page.getByRole('region', { name: `${project.name}'s canvas` }).click({ button: 'right', position: { x: 40, y: 400 } })
  await page.getByRole('menuitem', { name: 'Database' }).click()
  const adding = page.getByRole('dialog', { name: 'Add a database' })
  await expect(adding.getByRole('radio', { name: 'PostgreSQL' })).toBeFocused()
  const name = adding.getByRole('textbox', { name: 'Name' })
  await expect(name).toHaveValue('Postgres')
  await expect(adding.getByRole('combobox', { name: 'Version' }).getByRole('option')).toHaveText([/PostgreSQL 18, recommended/, 'PostgreSQL 19', 'PostgreSQL 17'])
  await adding.getByRole('radio', { name: 'Valkey' }).check()
  await expect(name).toHaveValue('Valkey')
  await name.fill('App')
  await adding.getByRole('button', { name: 'Add database' }).click()
  await expect(name).toHaveAccessibleDescription(/already used by another service/)
  await name.fill('Cache')
  await expect(name).toHaveAccessibleDescription(/reach it at cache\./)
  await adding.getByRole('button', { name: 'Add database' }).click()
  await expect(adding).toBeHidden()

  // Staged, with a volume, until it's deployed with the rest
  await expect(card(page, 'Cache')).toContainText('Not deployed')
  await expect(page.getByRole('list', { name: "Cache's volumes" }).getByRole('link', { name: 'Cache data' })).toBeVisible()
  await card(page, 'Cache').getByRole('link', { name: 'Cache', exact: true }).click()
  const cache = panel(page, 'Cache')
  const connecting = cache.getByRole('region', { name: 'Connect' })
  await expect(connecting).toContainText('${{cache.REDIS_URL}}')

  // The app gets its URL, and waits for it
  await connecting.getByRole('button', { name: 'Use in a service…' }).click()
  const using = page.getByRole('dialog', { name: 'Use Cache in a service' })
  await expect(using.getByRole('combobox', { name: 'Service' })).toHaveValue(app.id)
  await using.getByRole('textbox', { name: 'Variable' }).fill('PODINFO_CACHE_SERVER')
  await using.getByRole('button', { name: 'Add variable' }).click()
  await expect(using).toBeHidden()
  await expect(connecting).toContainText('App gets PODINFO_CACHE_SERVER once you deploy the changes.')
  await page.getByRole('button', { name: 'Deploy changes' }).click()
  await expect(card(page, 'Cache')).toContainText('Running', clusterTime)
  await expect(card(page, 'App')).toContainText('Running', clusterTime)

  // What its template says stays, and only its encrypted port opens
  await cache.getByRole('link', { name: 'Settings', exact: true }).click()
  await expect(cache.getByRole('textbox', { name: 'Image' })).toBeHidden()
  await cache.getByRole('checkbox', { name: "Open port 6380 on every node's address" }).check()
  await cache.getByRole('button', { name: 'Save' }).click()
  await page.getByRole('button', { name: 'Deploy changes' }).click()
  await expect(card(page, 'Cache')).toContainText('v2', clusterTime)
  await expect(card(page, 'Cache')).toContainText('Running', clusterTime)

  await cache.getByRole('link', { name: 'Overview' }).click()
  await connecting.getByRole('button', { name: 'Show details' }).click()
  const outside = new URL(await connecting.getByText(/^rediss:/).innerText())
  const download = page.waitForEvent('download')
  await connecting.getByRole('button', { name: 'Download certificate' }).click()
  const authority = await readFile(await (await download).path(), 'utf8')
  expect(await ask(outside, ['SET crates 3'], authority)).toBe('+OK +OK +OK')
  await expect(ask(outside, ['PING'])).rejects.toThrow()

  // What it was told outlives a restart
  await cache.getByRole('button', { name: 'Restart' }).click()
  await expect(card(page, 'Cache')).toContainText('Running', clusterTime)
  await expect.poll(() => ask(outside, ['GET crates'], authority).catch(String), clusterTime).toBe('+OK $1 3 +OK')

  // Hidden, its password is gone from the page, and one its URL couldn't have is refused
  await connecting.getByRole('button', { name: 'Hide details' }).click()
  await expect(connecting.getByText(/^rediss?:/)).toHaveCount(0)
  await cache.getByRole('link', { name: 'Variables', exact: true }).click()
  const password = cache.getByRole('textbox', { name: 'Value of REDIS_PASSWORD', exact: true })
  await password.fill('a/b')
  await cache.getByRole('button', { name: 'Save', exact: true }).click()
  await expect(password).toHaveAccessibleDescription(/REDIS_PASSWORD needs a value of letters, digits/)

  // Its volume can't be taken off it
  await cache.getByRole('link', { name: 'Volumes' }).click()
  await expect(cache.getByRole('region', { name: 'Disk location' })).toBeVisible()
  await expect(cache.getByRole('button', { name: 'Detach…' })).toBeHidden()
  await cache.getByRole('link', { name: 'Settings', exact: true }).click()
  await cache.getByRole('button', { name: 'Delete Cache…' }).click()
  await confirm(page, 'Delete Cache?', 'Delete Cache')
  await expect(card(page, 'Cache')).toBeHidden(clusterTime)
})
