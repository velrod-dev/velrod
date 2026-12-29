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
    await variables.getByRole('textbox', { name: 'Name of variable 1' }).fill('FRUIT')
    await variables.getByRole('textbox', { name: 'Value of FRUIT' }).fill('lemons')
    await variables.getByRole('button', { name: 'Save' }).click()
    await expect(variables.getByText('Saved. Services that refer to one that changed')).toBeVisible()
  })

  await test.step('references, picked from the dialog and typed', async () => {
    await open('variables')
    await inFront.getByRole('textbox', { name: 'Name of variable 1' }).fill('PODINFO_UI_MESSAGE')
    const value = inFront.getByRole('textbox', { name: 'Value of PODINFO_UI_MESSAGE' })
    const picking = page.getByRole('dialog', { name: 'Insert a reference' })
    const search = picking.getByRole('combobox', { name: 'Search variables' })
    await inFront.getByRole('button', { name: 'Insert a reference in PODINFO_UI_MESSAGE' }).click()
    await expect(picking.getByRole('group', { name: 'Stock' }).getByRole('option')).toContainText(['COUNT', 'VELROD_HOST', 'VELROD_PORT'])
    // By keyboard, found by what it's called
    await expect(search).toBeFocused()
    await search.fill('count')
    await expect(picking.getByRole('option')).toHaveCount(1)
    await page.keyboard.press('Enter')
    await expect(picking).toBeHidden()
    await expect(value).toBeFocused()
    await page.keyboard.type(' of ')
    // And with the mouse, found by whose it is
    await inFront.getByRole('button', { name: 'Insert a reference in PODINFO_UI_MESSAGE' }).click()
    await search.fill('shared')
    await picking.getByRole('option', { name: 'FRUIT' }).click()
    await expect(value).toHaveValue('${{stock.COUNT}} of ${{shared.FRUIT}}')

    // The raw editor has the same, and refuses one that leads nowhere
    await inFront.getByRole('button', { name: 'Raw editor' }).click()
    const raw = inFront.getByRole('textbox', { name: 'Variables, as a .env file' })
    await expect(raw).toHaveValue('PODINFO_UI_MESSAGE="${{stock.COUNT}} of ${{shared.FRUIT}}"')
    await raw.fill('PODINFO_UI_MESSAGE=${{stock.COUNT}} of ${{shared.FRUIT}}\nDB=${{postgres.URL}}')
    await inFront.getByRole('button', { name: 'Save' }).click()
    await expect(raw).toBeFocused()
    await expect(raw).toHaveAccessibleDescription(/DB refers to postgres\.URL, but the project has no service at postgres\./)
    // As the fields do, on the one it's about
    await inFront.getByRole('button', { name: 'Name and value fields' }).click()
    await inFront.getByRole('button', { name: 'Save' }).click()
    const db = inFront.getByRole('textbox', { name: 'Value of DB' })
    await expect(db).toBeFocused()
    await expect(db).toHaveAccessibleDescription(/DB refers to postgres\.URL/)
    await inFront.getByRole('button', { name: 'Remove DB' }).click()
    await inFront.getByRole('button', { name: 'Save' }).click()
    await expect(inFront.getByText('Saved and staged.')).toBeVisible()
    await expect(value).toHaveAttribute('placeholder', 'From stock.COUNT, shared.FRUIT')
    await expect(card(page, 'Front')).toContainText('UsesStock')
    // With a line between them, which that says in words
    await expect(page.locator('.react-flow__edge')).toHaveCount(1)
  })

  await test.step('one waits for the other', async () => {
    await page.getByRole('button', { name: 'Deploy changes' }).click()
    await inFront.getByRole('link', { name: 'Logs' }).click()
    await inFront.getByRole('combobox', { name: 'Show' }).selectOption({ index: 1 })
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
    // Typed over what's kept back, without showing it
    await stock.getByRole('textbox', { name: 'Value of COUNT' }).fill('Two crates')
    await stock.getByRole('button', { name: 'Save' }).click()
    await page.getByRole('region', { name: '2 changes to deploy' }).getByRole('button', { name: 'Review' }).click()
    const review = page.getByRole('dialog', { name: '2 changes to deploy' })
    await expect(review.getByRole('listitem').filter({ has: page.getByRole('heading', { name: 'Front' }) })).toContainText(
      'What PODINFO_UI_MESSAGE takes from Stock has changed.',
    )
    await review.getByRole('button', { name: 'Close' }).click()

    await open('settings')
    const start = inFront.getByRole('textbox', { name: 'Start command' })
    await start.fill('./podinfo --ui-message "$PODINFO_UI_MESSAGE" && true')
    await inFront.getByRole('button', { name: 'Save' }).click()
    await expect(start).toHaveAccessibleDescription(/needs a shell for &/)
    await start.fill('./podinfo --ui-message "$PODINFO_UI_MESSAGE, on sale"')
    await inFront.getByRole('button', { name: 'Save' }).click()
    await expect(inFront.getByText('Saved and staged. Deploy to apply it.')).toBeVisible()
    await page.getByRole('button', { name: 'Deploy changes' }).click()
    await inFront.getByRole('link', { name: 'Overview' }).click()
    await expect(card(page, 'Front')).toContainText('v2', clusterTime)
    await says(page, 'Two crates of lemons, on sale')
    await expect(page.getByRole('button', { name: 'Deploy changes' })).toBeHidden()
  })

  await test.step("what's deleted is missed", async () => {
    // Front's card is in the middle of a narrow canvas, with Stock's out of sight beside it
    await page.getByRole('button', { name: 'Fit every card in view' }).click()
    await card(page, 'Stock').getByRole('button', { name: 'Actions for Stock' }).click()
    await page.getByRole('menuitem', { name: 'Delete Stock…' }).click()
    await expect(page.getByRole('dialog', { name: 'Delete Stock?' })).toContainText("Front can't deploy until its variables no longer refer to it.")
    await confirm(page, 'Delete Stock?', 'Delete Stock')
    await expect(inFront).toContainText('PODINFO_UI_MESSAGE refers to stock.COUNT, but the project has no service at stock.')
  })
})
