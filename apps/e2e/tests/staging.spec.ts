import type { Page } from '@playwright/test'
import { address, card, clusterTime, confirm, expect, panel, podinfo, test } from './velrod.ts'

const bar = (page: Page) => page.getByRole('region', { name: /changes? to deploy$/ })
const review = (page: Page) => page.getByRole('dialog', { name: /changes? to deploy$/ })
const inReview = (page: Page, service: string) => review(page).getByRole('listitem').filter({ has: page.getByRole('heading', { name: service, exact: true }) })

test.use({ permissions: ['clipboard-read', 'clipboard-write'] })

test('sets up services one after another, discards what it changes its mind on, and deploys the rest at once', async ({ page, project, api }) => {
  test.slow()
  await page.goto(`/projects/${project.id}`)

  await test.step('one with everything, on tabs it keeps', async () => {
    await page.getByRole('region', { name: `${project.name}'s canvas` }).click({ button: 'right', position: { x: 40, y: 40 } })
    await page.getByRole('menuitem', { name: 'Image' }).click()
    const adding = panel(page, 'Add a service')
    const tabs = ['Overview', 'Releases', 'Metrics', 'Logs', 'Variables', 'Volumes', 'Settings']
    await expect(adding.getByRole('navigation', { name: "The new service's sections" }).getByRole('link')).toHaveText(tabs)
    await adding.getByRole('textbox', { name: 'Name', exact: true }).fill('Stock')
    await adding.getByRole('link', { name: 'Variables' }).click()
    // A .env file pasted where a name goes fills in a row for each
    await page.evaluate(() => navigator.clipboard.writeText('COUNT=Three crates\nLOG_LEVEL=info'))
    await adding.getByRole('textbox', { name: 'Name of variable 1' }).press('ControlOrMeta+v')
    await expect(adding.getByRole('textbox', { name: 'Value of COUNT' })).toHaveValue('Three crates')
    await adding.getByRole('button', { name: 'Remove LOG_LEVEL' }).click()
    // What's missing is on the other tab, which comes forward for it
    await adding.getByRole('button', { name: 'Add service' }).click()
    await expect(adding.getByRole('textbox', { name: 'Image' })).toBeFocused()
    await adding.getByRole('textbox', { name: 'Image' }).fill(podinfo.image('6.9.3'))
    await expect(adding.getByRole('spinbutton', { name: 'Port 1' }).or(adding.getByText('Its config names no port.')).first()).toBeVisible()

    // The slider and the number beside it are one value
    const memory = adding.getByRole('spinbutton', { name: 'Memory, in MiB' })
    await adding.getByRole('slider', { name: 'Memory, in MiB' }).press('Home')
    await expect(memory).toHaveValue('16')
    await memory.fill('100')
    await expect(adding.getByRole('slider', { name: 'Memory, in MiB' })).toHaveAttribute('aria-valuetext', /100/)
    await adding.getByRole('button', { name: 'Add service' }).click()
    await expect(card(page, 'Stock')).toContainText('New')

    await card(page, 'Stock').getByRole('link', { name: 'Stock', exact: true }).click()
    await expect(panel(page, 'Stock').getByRole('navigation', { name: "Stock's sections" }).getByRole('link')).toHaveText(tabs)
  })

  await test.step('one that waits for its image', async () => {
    await page.getByRole('toolbar', { name: 'Canvas' }).getByRole('button', { name: 'Add' }).click()
    await page.getByRole('menuitem', { name: 'Empty service' }).click()
    const adding = panel(page, 'Add a service')
    await adding.getByRole('textbox', { name: 'Name', exact: true }).fill('Later')
    await adding.getByRole('button', { name: 'Add service' }).click()
    await expect(bar(page)).toContainText('Later has no image yet, so it waits here.')
  })

  await api.addDraft(project, 'Front', { PODINFO_UI_MESSAGE: '${{stock.COUNT}} of lemons' })
  await page.reload()
  await expect(bar(page).getByRole('heading')).toHaveText('3 changes to deploy')

  await test.step('one discarded, and the rest deployed in order', async () => {
    await bar(page).getByRole('button', { name: 'Review' }).click()
    await inReview(page, 'Later').getByRole('button', { name: 'Discard… Later' }).click()
    await confirm(page, 'Discard Later?', 'Discard Later')
    await expect(review(page).getByRole('heading', { level: 1 })).toHaveText('2 changes to deploy')
    await expect(card(page, 'Later')).toBeHidden()
    await review(page).getByRole('button', { name: 'Deploy changes' }).click()
    await expect(review(page)).toBeHidden()
    await expect(bar(page)).toBeHidden()
    await expect(card(page, 'Front')).toContainText('Running', clusterTime)
    await expect(card(page, 'Stock')).toContainText('Running')
  })

  await test.step('changes to what runs, one discarded and then the rest', async () => {
    await card(page, 'Front').getByRole('link', { name: 'Front', exact: true }).click()
    const front = panel(page, 'Front')
    await expect(front.getByRole('region', { name: 'Open on every node' })).toBeVisible()
    const at = await address(page)
    expect(await (await page.request.get(`${at}/api/info`)).json()).toMatchObject({ message: 'Three crates of lemons' })

    await front.getByRole('link', { name: 'Settings' }).click()
    await front.getByRole('spinbutton', { name: 'Memory, in MiB' }).fill('128')
    await front.getByRole('spinbutton', { name: 'Replicas' }).fill('2')
    await front.getByRole('button', { name: 'Save' }).click()
    await expect(card(page, 'Front')).toContainText('2 changes')
    await front.getByRole('button', { name: 'Review' }).click()
    await expect(inReview(page, 'Front')).toContainText('from64 MiBto128 MiB')
    await inReview(page, 'Front').getByRole('button', { name: "Discard the change to Front's Memory" }).click()
    await confirm(page, 'Discard the change to Memory?', 'Discard change')
    await expect(review(page).getByRole('heading', { level: 1 })).toHaveText('1 change to deploy')
    await review(page).getByRole('button', { name: 'Close' }).click()
    await expect(front.getByRole('spinbutton', { name: 'Memory, in MiB' })).toHaveValue('64')
    await expect(front.getByRole('spinbutton', { name: 'Replicas' })).toHaveValue('2')

    await bar(page).getByRole('button', { name: 'Discard all…' }).click()
    await confirm(page, 'Discard all changes?', 'Discard all changes')
    await expect(bar(page)).toBeHidden()
    await expect(front.getByRole('spinbutton', { name: 'Replicas' })).toHaveValue('1')
  })
})
