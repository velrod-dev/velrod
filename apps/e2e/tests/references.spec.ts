import type { Page } from '@playwright/test'
import { address, card, clusterTime, confirm, expect, panel, test } from './velrod.ts'

// What podinfo answers with, once its new release does
const says = (page: Page, message: string) =>
  expect
    .poll(async () => {
      const res = await page.request.get(`${await address(page)}/api/info`, { timeout: 5_000 }).catch(() => undefined)
      return res?.ok() ? (await res.json()).message : res?.status()
    }, clusterTime)
    .toBe(message)

test("deploys services in the order their variables refer to each other, and again as what they take changes", async ({ page, project, api }) => {
  // Two deploys of two services
  test.slow()
  await api.addDraft(project, 'Stock', { COUNT: 'Three crates' })
  const front = await api.addDraft(project, 'Front')
  const inFront = panel(page, 'Front')
  const open = async (tab: string) => {
    await page.goto(`/projects/${project.id}?service=${front.id}&tab=${tab}`)
    await expect(inFront).toBeVisible()
  }

  await test.step('a shared variable', async () => {
    await page.goto(`/projects/${project.id}/settings`)
    const variables = page.getByRole('region', { name: 'Shared variables' })
    await variables.getByRole('button', { name: 'Add variables' }).click()
    await variables.getByRole('textbox', { name: 'Variables' }).fill('FRUIT=lemons')
    await variables.getByRole('button', { name: 'Save variables' }).click()
    await expect(variables.getByText('Saved 1 variable.')).toBeVisible()
  })

  const insert = async (from: string, key: string) => {
    await inFront.getByRole('button', { name: 'Insert a reference' }).click()
    await page.getByRole('menuitem', { name: from }).click()
    await page.getByRole('menuitem', { name: key, exact: true }).click()
    await expect(inFront.getByRole('textbox', { name: 'Variables' })).toBeFocused()
  }
  await test.step('references, from the menu and typed', async () => {
    await open('variables')
    await inFront.getByRole('button', { name: 'Add variables' }).click()
    const field = inFront.getByRole('textbox', { name: 'Variables' })
    await field.pressSequentially('PODINFO_UI_MESSAGE=')
    await insert('Stock', 'COUNT')
    await page.keyboard.type(' of ')
    await insert('Shared variables', 'FRUIT')
    await expect(field).toHaveValue('PODINFO_UI_MESSAGE=${{stock.COUNT}} of ${{shared.FRUIT}}')
    // One that leads nowhere is refused
    await page.keyboard.type('\nDB=${{postgres.URL}}')
    await inFront.getByRole('button', { name: 'Save variables' }).click()
    await expect(field).toBeFocused()
    await expect(field).toHaveAccessibleDescription(/DB refers to postgres\.URL, but the project has no service at postgres\./)
    await field.fill('PODINFO_UI_MESSAGE=${{stock.COUNT}} of ${{shared.FRUIT}}')
    await inFront.getByRole('button', { name: 'Save variables' }).click()
    await expect(inFront.getByRole('listitem').filter({ hasText: 'PODINFO_UI_MESSAGE' })).toContainText('from stock.COUNT, shared.FRUIT')
    await expect(card(page, 'Front')).toContainText('UsesStock')
    // With a line between them, which that says in words
    await expect(page.locator('.react-flow__edge')).toHaveCount(1)
  })

  await test.step('one waits for the other', async () => {
    await page.getByRole('button', { name: 'Deploy changes' }).click()
    await inFront.getByRole('link', { name: 'Releases' }).click()
    const log = inFront.getByRole('log', { name: "v1's deploy log" })
    await expect(log).toContainText('Waiting for Stock to deploy, which its variables refer to.', clusterTime)
    await expect(log).toContainText('v1 is live', clusterTime)
    await expect(card(page, 'Stock')).toContainText('Running')
    await inFront.getByRole('link', { name: 'Overview' }).click()
    await says(page, 'Three crates of lemons')
  })

  await test.step('a new value there, and a start command here', async () => {
    await page.goto(`/projects/${project.id}?service=${(await api.services(project)).find((s) => s.name === 'Stock')!.id}&tab=variables`)
    const stock = panel(page, 'Stock')
    await stock.getByRole('button', { name: 'Edit variables' }).click()
    await stock.getByRole('textbox', { name: 'Variables' }).fill('COUNT=Two crates')
    await stock.getByRole('button', { name: 'Save variables' }).click()
    const staged = page.getByRole('region', { name: "2 services have changes that aren't deployed" })
    await expect(staged).toContainText('Front: what PODINFO_UI_MESSAGE takes from Stock has changed.')

    await open('settings')
    const start = inFront.getByRole('textbox', { name: 'Start command' })
    await start.fill('./podinfo --ui-message "$PODINFO_UI_MESSAGE" && true')
    await inFront.getByRole('button', { name: 'Save settings' }).click()
    await expect(start).toHaveAccessibleDescription(/needs a shell for &/)
    await start.fill('./podinfo --ui-message "$PODINFO_UI_MESSAGE, on sale"')
    await inFront.getByRole('button', { name: 'Save settings' }).click()
    await expect(inFront.getByText('Saved. Deploy the changes')).toBeVisible()
    await page.getByRole('button', { name: 'Deploy changes' }).click()
    await inFront.getByRole('link', { name: 'Overview' }).click()
    await expect(card(page, 'Front')).toContainText('v2', clusterTime)
    await says(page, 'Two crates of lemons, on sale')
    await expect(page.getByRole('button', { name: 'Deploy changes' })).toBeHidden()
  })

  await test.step("what's deleted is missed", async () => {
    await card(page, 'Stock').getByRole('button', { name: 'Actions for Stock' }).click()
    await page.getByRole('menuitem', { name: 'Delete Stock…' }).click()
    await expect(page.getByRole('dialog', { name: 'Delete Stock?' })).toContainText("Front can't deploy until its variables no longer refer to it.")
    await confirm(page, 'Delete Stock?', 'Delete Stock')
    await expect(inFront).toContainText('PODINFO_UI_MESSAGE refers to stock.COUNT, but the project has no service at stock.')
  })
})
