import { randomBytes } from 'node:crypto'
import { expect, test as base, type APIRequestContext, type Page } from '@playwright/test'
import type { ClusterList, NewProject, NewService, Project, Release, Service, ServiceSettings } from '../../dashboard/src/api/api.gen'
import { signedIn } from './people.ts'

export { expect }

// An app to deploy, small and on a registry with no pull limits, which answers with the message in PODINFO_UI_MESSAGE
export const podinfo = (version: '6.9.3' | '6.9.4') => `ghcr.io/stefanprodan/podinfo:${version}`
export const podinfoPort = 9898

const running: ServiceSettings = {
  image: podinfo('6.9.3'),
  ports: [{ number: podinfoPort, onNodes: true }],
  health: '/healthz',
  cpu: 50,
  memory: 64,
  replicas: 1,
}

/** Velrod's API as the admin, for what a test needs to be there before it starts. */
type Api = ReturnType<typeof api>
function api(request: APIRequestContext) {
  const call = async <T>(method: string, path: string, data?: unknown): Promise<T> => {
    const res = await request.fetch(`/api/v1${path}`, { method, data })
    expect(res.ok(), `${method} ${path}: ${res.status()} ${await res.text()}`).toBe(true)
    return res.status() === 204 ? (undefined as T) : res.json()
  }
  const service = (id: string) => call<Service>('GET', `/services/${id}`)
  return {
    /** The one cluster, which setup.ts connected. */
    cluster: async () => (await call<ClusterList>('GET', '/clusters')).items[0],
    addProject: (project: NewProject) => call<Project>('POST', '/projects', project),
    deleteProject: (id: string) => call<void>('DELETE', `/projects/${id}`),
    /** A service that asks for no replicas, so there's nothing to wait for but its card. */
    addIdleService: (project: Project, name: string) =>
      call<Service>('POST', `/projects/${project.id}/services`, { name, settings: { ...running, replicas: 0 } } satisfies NewService),
    /** podinfo, once it runs, answering with message. */
    addRunningService: async (project: Project, name: string, message: string) => {
      const { id } = await call<Service>('POST', `/projects/${project.id}/services`, {
        name,
        settings: running,
        variables: { PODINFO_UI_MESSAGE: message },
      } satisfies NewService)
      await expect.poll(async () => (await service(id)).status?.ready, { message: `${name} to run`, timeout: 90_000 }).toBe(1)
      return service(id)
    },
    releases: async (id: string) => (await call<{ items: Release[] }>('GET', `/services/${id}/releases`)).items,
  }
}

type Fixtures = {
  api: Api
  /** A project of the test's own, on the cluster, deleted with everything in it once the test is done. */
  project: Project
  /** Fails the test on any error in the browser's console, such as what the page's policy refuses. */
  quiet: void
}

export const test = base.extend<Fixtures>({
  api: async ({ playwright, baseURL, ignoreHTTPSErrors }, use) => {
    // Whoever the test's page is signed in as
    const request = await playwright.request.newContext({ baseURL, ignoreHTTPSErrors, storageState: signedIn.admin })
    await use(api(request))
    await request.dispose()
  },
  project: async ({ api }, use) => {
    const project = await api.addProject({ name: unique('Shop'), clusterId: (await api.cluster()).id })
    await use(project)
    await api.deleteProject(project.id)
  },
  quiet: [
    async ({ context }, use) => {
      const said: string[] = []
      context.on('console', (message) => {
        // A refused request is the test's own business, which the browser reports here too
        if (message.type() === 'error' && !message.text().startsWith('Failed to load resource')) said.push(message.text())
      })
      context.on('weberror', (error) => said.push(String(error.error())))
      await use()
      expect(said, "errors in the browser's console").toEqual([])
    },
    { auto: true },
  ],
})

/** A name no other test, or try at this one, has. */
export const unique = (name: string) => `${name} ${randomBytes(3).toString('hex')}`

/** A service's card on its project's canvas. */
export const card = (page: Page, name: string) =>
  page.getByRole('article').filter({ has: page.getByRole('link', { name, exact: true }) })

/** The panel docked beside the canvas. */
export const panel = (page: Page, title: string) => page.getByRole('complementary', { name: title, exact: true })

/** Confirms a dialog, which closes once what it asks for has started, and stays to say why when it hasn't. */
export async function confirm(page: Page, title: string, button: string) {
  const dialog = page.getByRole('dialog', { name: title })
  await dialog.getByRole('button', { name: button }).click()
  await expect(dialog).toBeHidden()
}

/** Opens one of a service's tabs, by its card and then its panel. */
export async function open(page: Page, name: string, tab: string) {
  await card(page, name).getByRole('link', { name, exact: true }).click()
  await panel(page, name).getByRole('link', { name: tab, exact: true }).click()
  return panel(page, name)
}

/** What podinfo says of itself at the address, or nothing when nothing answers there. */
export async function answerAt(request: APIRequestContext, address: string) {
  const res = await request.get(`${address}/api/info`, { timeout: 5_000 }).catch(() => undefined)
  return res?.ok() ? ((await res.json()) as { message: string; version: string }) : undefined
}
