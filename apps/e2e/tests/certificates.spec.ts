import { clusterTime, confirm, expect, test } from './velrod.ts'

test("renews the certificates of a cluster's control plane", async ({ page, project, api }) => {
  // Velrod may take a minute to read them first, and the control plane restarts
  test.setTimeout(4 * 60_000)
  const cluster = await api.cluster()
  await page.goto(`/clusters/${cluster.id}/operations`)
  const row = page.getByRole('group').filter({ has: page.getByText('Kubernetes certificates', { exact: true }) })
  await expect(row.getByText(/^Valid until /)).toBeVisible(clusterTime)

  await page.getByRole('button', { name: 'Renew the certificates' }).click()
  await confirm(page, `Renew ${cluster.name}'s certificates?`, 'Renew certificates')
  await expect(row.getByText(/^Renewed .+, in \d+ (seconds|minutes)\.$/)).toBeVisible(clusterTime)
  await expect(row.getByText(/^Valid until /)).toBeVisible()
  await expect(row.getByRole('row', { name: /^admin\.conf, apiserver, .+ Velrod, or an upgrade$/ })).toBeVisible()

  // The control plane runs with them: it takes a deploy, start to finish
  await api.addRunningService(project, 'Web', 'After the renewal')
})
