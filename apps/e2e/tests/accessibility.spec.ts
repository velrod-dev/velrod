import AxeBuilder from '@axe-core/playwright'
import { expect, test } from './velrod.ts'

// WCAG 2.2 at levels A and AA
const rules = ['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa', 'wcag22aa']

// The page's own policy keeps axe's script out too
test.use({ bypassCSP: true })

for (const colorScheme of ['light', 'dark'] as const) {
  test.describe(colorScheme, () => {
    test.use({ colorScheme })

    test('pages pass WCAG 2.2 AA, as far as axe can tell', async ({ page, project, api }) => {
      const service = await api.addIdleService(project, 'Web')
      const cluster = await api.cluster()
      const at = `/projects/${project.id}`
      for (const path of [
        '/', '/projects', '/projects/new', '/clusters', `/clusters/${cluster.id}`, `/clusters/${cluster.id}/operations`,
        '/clusters/connect', '/nodes', '/users', '/users/invite', at, `${at}?add=image`, `${at}?add=empty&tab=variables`, `${at}?service=${service.id}`,
        `${at}?service=${service.id}&tab=settings`, `${at}?service=${service.id}&tab=releases`, `${at}?service=${service.id}&tab=metrics`,
        `${at}?service=${service.id}&tab=logs`, `${at}?service=${service.id}&tab=variables`,
        `${at}?service=${service.id}&tab=volumes`, `${at}/observability`, `${at}/logs`, `${at}/settings`,
      ]) {
        await test.step(path, async () => {
          await page.goto(path)
          await expect(page.getByRole('heading', { level: 1 })).toBeVisible()
          await page.waitForLoadState('networkidle')
          const { violations } = await new AxeBuilder({ page }).withTags(rules).analyze()
          expect.soft(violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target.join(' ')).join(', ')}`), path).toEqual([])
        })
      }
      await test.step('picking a reference', async () => {
        await page.goto(`${at}?service=${service.id}&tab=variables`)
        await page.getByRole('button', { name: 'Insert a reference in variable 1' }).click()
        await expect(page.getByRole('dialog', { name: 'Insert a reference' }).getByRole('option').first()).toBeVisible()
        const { violations } = await new AxeBuilder({ page }).withTags(rules).analyze()
        expect.soft(violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target.join(' ')).join(', ')}`)).toEqual([])
      })
      await test.step('the changes to deploy', async () => {
        const worker = await api.addDraft(project, 'Worker', undefined, [{ path: '/data' }])
        await page.goto(`${at}?service=${worker.id}&tab=volumes`)
        await expect(page.getByRole('region', { name: 'Worker data' })).toContainText('Not placed yet')
        // The chart library's own grey is too faint in the dark, and axe doesn't read text in an SVG
        await expect(page.locator('.recharts-cartesian-axis-tick-value').first()).not.toHaveCSS('fill', 'rgb(102, 102, 102)')
        const tab = await new AxeBuilder({ page }).withTags(rules).analyze()
        expect.soft(tab.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target.join(' ')).join(', ')}`), "a volume's card").toEqual([])
        await page.goto(at)
        await expect(page.getByRole('link', { name: 'Worker data' })).toBeVisible()
        const canvas = await new AxeBuilder({ page }).withTags(rules).analyze()
        expect.soft(canvas.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target.join(' ')).join(', ')}`), 'a volume').toEqual([])
        await page.getByRole('button', { name: 'Review' }).click()
        await expect(page.getByRole('dialog', { name: '1 change to deploy' })).toBeVisible()
        const { violations } = await new AxeBuilder({ page }).withTags(rules).analyze()
        expect.soft(violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target.join(' ')).join(', ')}`)).toEqual([])
      })
    })
  })
}

test("what takes focus in a panel isn't behind what sticks at its edges", async ({ page, project, api }) => {
  await page.setViewportSize({ width: 1280, height: 720 })
  const service = await api.addIdleService(project, 'Web')
  await page.goto(`/projects/${project.id}?service=${service.id}&tab=settings`)
  await page.getByRole('button', { name: 'Delete Web…' }).focus()
  // Up through the form, whose Save button sticks at the bottom, and back down
  for (const key of [...Array<string>(14).fill('Shift+Tab'), ...Array<string>(14).fill('Tab')]) {
    await page.keyboard.press(key)
    const covered = await page.evaluate(() => {
      const focused = document.activeElement!
      const { left, top, width, height } = focused.getBoundingClientRect()
      const there = document.elementFromPoint(left + width / 2, top + height / 2)
      return focused.contains(there) || there?.contains(focused) ? '' : focused.outerHTML.slice(0, 120)
    })
    expect.soft(covered, key).toBe('')
  }
})
