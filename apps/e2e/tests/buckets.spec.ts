import type { Locator } from '@playwright/test'
import { docker, nodes } from '../lab/lab.ts'
import { signed, type Key } from './s3.ts'
import { card, clusterTime, confirm, expect, panel, test } from './velrod.ts'

// One of a bucket's details, which the page shows once they're asked for
const detail = (of: Locator, term: string) =>
  of.getByRole('term').filter({ hasText: term }).locator('xpath=following-sibling::dd[1]/span[1]').innerText()

test('keeps an app files in a bucket, and changes its key', async ({ page, project, api }) => {
  // Several deploys
  test.setTimeout(6 * 60_000)
  await api.addDraft(project, 'App')
  await page.goto(`/projects/${project.id}`)

  // Changing one's mind, from a database to a bucket
  await page.getByRole('button', { name: 'Add', exact: true }).click()
  await page.getByRole('menuitem', { name: 'Database' }).click()
  await expect(page.getByRole('dialog', { name: 'Add a database' })).toBeVisible()
  await page.keyboard.press('Escape')
  await page.getByRole('button', { name: 'Add', exact: true }).click()
  await page.getByRole('menuitem', { name: 'Bucket' }).click()
  const adding = page.getByRole('dialog', { name: 'Add a bucket' })
  const name = adding.getByRole('textbox', { name: 'Name' })
  await expect(name).toBeFocused()
  await expect(name).toHaveValue('Bucket')
  await name.fill('Up')
  await adding.getByRole('button', { name: 'Add bucket' }).click()
  await expect(name).toHaveAccessibleDescription(/needs at least 3 letters or digits/)
  await name.fill('Uploads')
  await adding.getByRole('button', { name: 'Add bucket' }).click()
  await expect(adding).toBeHidden()
  await expect(card(page, 'Uploads')).toContainText('Nothing yet')

  // The app gets all it takes at once, by the names its S3 client reads
  await card(page, 'Uploads').getByRole('link', { name: 'Uploads', exact: true }).click()
  const uploads = panel(page, 'Uploads')
  const connect = uploads.getByRole('region', { name: 'Connect' })
  await expect(uploads.getByRole('link', { name: 'Variables', exact: true })).toBeHidden()
  await connect.getByRole('button', { name: 'Use in a service…' }).click()
  const using = page.getByRole('dialog', { name: 'Use Uploads in a service' })
  await expect(using.getByRole('textbox')).toHaveCount(5)
  await using.getByRole('textbox', { name: 'Bucket' }).fill('FILES')
  await using.getByRole('button', { name: 'Add variables' }).click()
  await expect(using).toBeHidden()
  await expect(connect).toContainText('App gets FILES, AWS_ENDPOINT_URL,')

  const deploy = async (release: string) => {
    await page.getByRole('button', { name: 'Deploy changes' }).click()
    for (const service of ['Uploads', 'App']) await expect(card(page, service)).toContainText(new RegExp(`Running.*${release}`), clusterTime)
  }
  await deploy('v1')

  // From inside the project, with what the app was given
  const app = (...command: string[]) =>
    docker('exec', nodes.controlPlane, 'kubectl', '-n', project.environment.namespace, 'exec', 'deploy/app', '-c', 'app', '--', ...command)
  const given = async (): Promise<Key> => ({ id: await app('printenv', 'AWS_ACCESS_KEY_ID'), secret: await app('printenv', 'AWS_SECRET_ACCESS_KEY') })
  expect(await app('printenv', 'FILES', 'AWS_ENDPOINT_URL', 'AWS_REGION')).toBe('uploads\nhttp://uploads:3900\nauto')
  const file = 'http://uploads:3900/uploads/notes/one.txt'
  const ask = (url: string, ...options: string[]) => app('curl', '-s', '-w', ' %{http_code}', ...options, url)
  const first = await given()
  expect(await ask(signed('PUT', file, first), '-X', 'PUT', '-d', 'three crates')).toBe('200')
  expect(await ask(signed('GET', file, first))).toBe('three crates 200')
  expect(await ask(file)).toMatch(/ 403$/)

  // Its details show what runs
  await connect.getByRole('button', { name: 'Show details' }).click()
  await expect.poll(() => detail(connect, 'Access key ID')).toBe(first.id)
  expect(await detail(connect, 'Secret access key')).toBe(first.secret)

  const rotate = async () => {
    await uploads.getByRole('link', { name: 'Settings', exact: true }).click()
    await uploads.getByRole('button', { name: 'Rotate key…' }).click()
    await confirm(page, "Rotate Uploads's key?", 'Rotate key')
    await expect(uploads.getByText('New key staged. Deploy to apply it.')).toBeVisible()
    await expect(card(page, 'Uploads')).toContainText('1 change')
  }
  await rotate()
  await deploy('v2')
  const second = await given()
  expect(second.id).not.toBe(first.id)
  for (const key of [first, second]) expect(await ask(signed('GET', file, key))).toBe('three crates 200')

  // The old one works until it's revoked, and what the bucket holds was read after its deploy
  await expect(card(page, 'Uploads')).toContainText('1 file, 12 B')
  await uploads.getByRole('link', { name: 'Overview' }).click()
  await expect(connect).toContainText('1 old key still works.')
  await connect.getByRole('button', { name: 'Revoke old key…' }).click()
  await confirm(page, "Revoke Uploads's old key?", 'Revoke 1 old key')
  await expect(connect).toContainText("Revoked Uploads's old keys.")
  await expect(connect.getByRole('heading', { name: 'Connect' })).toBeFocused()
  await expect(uploads.getByText('Revoked 1 old key.')).toBeVisible()
  expect(await ask(signed('GET', file, first))).toMatch(/ 403$/)

  // Going back to the release that had it keeps the current key, as the bucket would never start with a revoked one
  await uploads.getByRole('link', { name: 'Releases' }).click()
  await uploads.getByRole('button', { name: 'Roll back to v1' }).click()
  await confirm(page, 'Roll back to v1?', 'Roll back to v1')
  await expect(card(page, 'Uploads')).toContainText(/Running.*v3/, clusterTime)
  expect(await ask(signed('GET', file, second))).toBe('three crates 200')

  await uploads.getByRole('link', { name: 'Settings', exact: true }).click()
  await uploads.getByRole('button', { name: 'Delete Uploads…' }).click()
  await confirm(page, 'Delete Uploads?', 'Delete Uploads')
  await expect(card(page, 'Uploads')).toBeHidden(clusterTime)
})
