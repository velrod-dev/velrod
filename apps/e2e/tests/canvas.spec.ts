import type { Locator, Page } from '@playwright/test'
import { card, clusterTime, confirm, expect, panel, test } from './velrod.ts'

// Where a card is on the page, rounded, as the canvas may be zoomed
async function place(of: Locator) {
  const box = (await of.boundingBox())!
  return { x: Math.round(box.x), y: Math.round(box.y) }
}

// The canvas saves a moment after the last move
const saved = (page: Page) => page.waitForResponse((res) => res.url().endsWith('/layout') && res.request().method() === 'PUT' && res.ok())

test('moves cards with the mouse and the keyboard, and keeps them there', async ({ page, project, api }) => {
  await api.addIdleService(project, 'Web')
  await api.addIdleService(project, 'Worker')
  await page.goto(`/projects/${project.id}`)
  const web = card(page, 'Web')
  const worker = card(page, 'Worker')
  await expect(web).toContainText('Stopped')

  await test.step('dragged', async () => {
    const [from, beside] = [await place(web), await place(worker)]
    const save = saved(page)
    await web.hover({ position: { x: 60, y: 130 } })
    await page.mouse.down()
    await page.mouse.move(from.x + 60, from.y + 130 + 160, { steps: 8 })
    await page.mouse.up()
    await save
    expect((await place(web)).y).toBeGreaterThan(from.y + 100)
    expect(await place(worker)).toEqual(beside)
  })

  await test.step('picked up with Enter, and moved with an arrow key', async () => {
    const from = await place(worker)
    const save = saved(page)
    await page.getByRole('group', { name: 'Worker' }).press('Enter')
    await page.keyboard.press('Shift+ArrowUp')
    await save
    expect((await place(worker)).y).toBeLessThan(from.y)
  })

  await test.step('the same for whoever opens the project next', async () => {
    // How far apart in card widths, as opening the canvas zooms to fit every card
    const apart = async () => {
      const [a, b] = [await place(web), await place(worker)]
      const { width } = (await web.boundingBox())!
      return [(b.x - a.x) / width, (b.y - a.y) / width].map((n) => Math.round(n * 20) / 20)
    }
    const before = await apart()
    await page.reload()
    await expect(web).toBeVisible()
    await expect.poll(apart).toEqual(before)
  })
})

test('opens a service beside the canvas, and its actions from its card', async ({ page, project, api }) => {
  await api.addIdleService(project, 'Web')
  await page.goto(`/projects/${project.id}`)
  const link = card(page, 'Web').getByRole('link', { name: 'Web', exact: true })

  await link.press('Enter')
  await expect(panel(page, 'Web').getByRole('heading', { name: 'Web' })).toBeFocused()
  // In the middle of what the panel leaves of the canvas
  await expect
    .poll(async () => {
      const [on, at] = [(await page.getByRole('region', { name: `${project.name}'s canvas` }).boundingBox())!, (await card(page, 'Web').boundingBox())!]
      return Math.abs(at.x + at.width / 2 - (on.x + on.width / 2))
    })
    .toBeLessThan(8)
  await page.keyboard.press('Escape')
  await expect(panel(page, 'Web')).toBeHidden()
  await expect(link).toBeFocused()

  await card(page, 'Web').click({ button: 'right', position: { x: 60, y: 130 } })
  await expect(page.getByRole('menuitem', { name: 'Releases' })).toBeVisible()
  await expect(page.getByRole('menuitem', { name: 'Add volume…' })).toBeVisible()
  await expect(page.getByRole('menuitem', { name: /^Move/ })).toHaveCount(0)
  await page.getByRole('menuitem', { name: 'Delete Web…' }).click()
  await confirm(page, 'Delete Web?', 'Delete Web')
  await expect(card(page, 'Web')).toBeHidden(clusterTime)
  await expect(page.getByRole('heading', { name: 'No services yet' })).toBeVisible()

  await page.getByRole('region', { name: `${project.name}'s canvas` }).click({ button: 'right', position: { x: 40, y: 40 } })
  await expect(page.getByRole('menuitem', { disabled: true })).toContainText(['GitHub repository', 'Database', 'Template'])
  await page.getByRole('menuitem', { name: 'Image' }).click()
  await expect(panel(page, 'Add a service')).toBeVisible()
})
