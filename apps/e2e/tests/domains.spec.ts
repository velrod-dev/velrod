import { execFileSync } from 'node:child_process'
import { randomBytes } from 'node:crypto'
import { controlPlaneAddress, nodes } from '../lab/lab.ts'
import { signed } from './s3.ts'
import { card, clusterTime, confirm, expect, panel, test, unique } from './velrod.ts'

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

  await test.step('a bucket, which takes and gives files by signed links alone', async () => {
    const bucket = await api.addBucket(project, 'Files')
    const files = `${unique('files')}.velrod.test`
    await page.goto(`/projects/${project.id}?service=${bucket.id}`)
    const panelOf = panel(page, 'Files')
    await panelOf.getByRole('button', { name: 'Add domain' }).click()
    await page.getByRole('textbox', { name: 'Domain' }).fill(files)
    await page.getByRole('radio', { name: "The cluster's own authority" }).check()
    await confirm(page, 'Add a domain to Files', 'Add domain')
    await page.getByRole('button', { name: 'Deploy changes' }).click()
    await expect(card(page, 'Files')).toContainText('Running', clusterTime)

    const { bucket: name, publicEndpoint, accessKeyId: id, secretAccessKey: secret } = await api.bucketConnection(bucket)
    expect(publicEndpoint).toBe(`https://${files}`)
    // Names S3 clients encode, in folders, one of them empty, as what's in between mustn't rewrite them
    const file = `${publicEndpoint}/${name}/a%20b//c%2Bd.bin`
    const body = randomBytes(40 * 1024 * 1024)
    const ask = async (url: string, options: string[], input?: Buffer) => {
      const curl = ['-sk', '--resolve', `${files}:443:${await controlPlaneAddress()}`, '-w', '%{http_code}', ...options, url]
      return execFileSync('curl', curl, { input, maxBuffer: 64 * 1024 * 1024 })
    }
    await expect(async () => expect((await ask(signed('PUT', file, { id, secret }), ['-T', '-'], body)).toString()).toBe('200')).toPass(clusterTime)
    const back = await ask(signed('GET', file, { id, secret }), [])
    expect(back.subarray(0, -3).equals(body)).toBe(true)
    expect((await ask(file, ['-o', '/dev/null'])).toString()).toBe('403')
  })

  await test.step('removed', async () => {
    await page.goto(`/projects/${project.id}?service=${service.id}`)
    await web.getByRole('button', { name: `Actions for ${hostname}` }).click()
    await page.getByRole('menuitem', { name: 'Remove…' }).click()
    await confirm(page, `Remove ${hostname}?`, 'Remove domain')
    await expect(web.getByText(`Removed ${hostname}.`)).toBeVisible()
  })
})
