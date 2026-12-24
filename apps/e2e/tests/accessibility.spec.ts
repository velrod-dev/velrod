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
        '/clusters/connect', '/nodes', '/users', '/users/invite', at, `${at}?add=image`, `${at}?service=${service.id}`,
        `${at}?service=${service.id}&tab=settings`, `${at}/observability`, `${at}/logs`, `${at}/settings`,
      ]) {
        await test.step(path, async () => {
          await page.goto(path)
          await expect(page.getByRole('heading', { level: 1 })).toBeVisible()
          await page.waitForLoadState('networkidle')
          const { violations } = await new AxeBuilder({ page }).withTags(rules).analyze()
          expect.soft(violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target.join(' ')).join(', ')}`), path).toEqual([])
        })
      }
    })
  })
}
