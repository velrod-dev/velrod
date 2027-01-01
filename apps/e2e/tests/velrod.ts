import { randomBytes } from 'node:crypto'
import { expect, test as base, type APIRequestContext, type BrowserContext, type Page } from '@playwright/test'
import type { BucketConnection, ClusterList, NewFromTemplate, NewProject, NewService, Project, Service, ServiceList, ServiceSettings } from '../../dashboard/src/api/api.gen'

export { expect }

/** For what the cluster does in its own time, such as pull an image or stop a Pod. */
export const clusterTime = { timeout: 90_000 }

/** An app to deploy, small and on a registry with no pull limits, which answers with the message in PODINFO_UI_MESSAGE. */
export const podinfo = {
  image: (version: '6.9.3' | '6.9.4') => `ghcr.io/stefanprodan/podinfo:${version}`,
  port: 9898,
}

const settings: ServiceSettings = {
  image: podinfo.image('6.9.3'),
  ports: [{ number: podinfo.port, onNodes: true }],
  health: '/healthz',
  cpu: 50,
  memory: 64,
  replicas: 1,
}

/** Velrod's API, for what a test needs to be there before it starts. */
function api(request: APIRequestContext) {
  const call = async <T>(method: string, path: string, data?: unknown): Promise<T> => {
    const res = await request.fetch(`/api/v1${path}`, { method, data })
    expect(res.ok(), `${method} ${path}: ${res.status()} ${await res.text()}`).toBe(true)
    return res.status() === 204 ? (undefined as T) : res.json()
  }
  const addService = (project: Project, service: NewService) => call<Service>('POST', `/projects/${project.id}/services`, service)
  return {
    /** The one cluster, which setup.ts connected. */
    cluster: async () => (await call<ClusterList>('GET', '/clusters')).items[0],
    addProject: (project: NewProject) => call<Project>('POST', '/projects', project),
    deleteProject: (id: string) => call<void>('DELETE', `/projects/${id}`),
    deleteService: (id: string) => call<Service>('DELETE', `/services/${id}`),
    services: async (project: Project) => (await call<ServiceList>('GET', `/projects/${project.id}/services`)).items,
    /** A service that asks for no replicas, so there's nothing to wait for but its card. */
    addIdleService: (project: Project, name: string) => addService(project, { name, settings: { ...settings, replicas: 0 } }),
    /** podinfo, not deployed yet. */
    addDraft: (project: Project, name: string, variables?: Record<string, string>, volumes?: NewService['volumes']) =>
      addService(project, { name, settings, variables, volumes, deploy: false }),
    /** A bucket, not deployed yet. */
    addBucket: async (project: Project, name: string) =>
      (await call<ServiceList>('POST', `/projects/${project.id}/templates`, { template: 'bucket', name } satisfies NewFromTemplate)).items[0],
    bucketConnection: (bucket: Service) => call<BucketConnection>('POST', `/services/${bucket.id}/bucket/connection`),
    /** podinfo, once it runs, answering with message. */
    addRunningService: async (project: Project, name: string, message: string) => {
      const service = await addService(project, { name, settings, variables: { PODINFO_UI_MESSAGE: message } })
      const ready = async () => (await call<Service>('GET', `/services/${service.id}`)).status?.ready
      await expect.poll(ready, { message: `${name} to run`, ...clusterTime }).toBe(1)
      return service
    },
  }
}

type Fixtures = {
  /** As whoever the test starts signed in as. */
  api: ReturnType<typeof api>
  /** A project of the test's own, on the cluster, deleted with everything in it once the test is done. */
  project: Project
  /** Fails the test on any error in the console of any page it opens, such as what the page's policy refuses. */
  quiet: void
}

export const test = base.extend<Fixtures>({
  api: ({ request }, use) => use(api(request)),
  project: async ({ api }, use) => {
    const project = await api.addProject({ name: unique('Shop'), clusterId: (await api.cluster()).id })
    await use(project)
    await api.deleteProject(project.id)
  },
  quiet: [
    async ({ browser }, use) => {
      const said: string[] = []
      const listen = (context: BrowserContext) => {
        context.on('console', (message) => {
          // A refused request is the test's own business, which the browser reports here too
          if (message.type() === 'error' && !message.text().startsWith('Failed to load resource')) said.push(message.text())
        })
        context.on('weberror', (error) => said.push(String(error.error())))
      }
      // Whoever's it is, as a test may bring in someone else
      browser.on('context', listen)
      await use()
      browser.off('context', listen)
      expect(said, "errors in the browser's console").toEqual([])
    },
    { auto: true },
  ],
})

/** A name no other test, or try at this one, has. */
export const unique = (name: string) => `${name}-${randomBytes(3).toString('hex')}`

/** A service's card on its project's canvas. */
export const card = (page: Page, name: string) =>
  page.getByRole('article').filter({ has: page.getByRole('link', { name, exact: true }) })

/** The panel docked beside the canvas. */
export const panel = (page: Page, title: string) => page.getByRole('complementary', { name: title, exact: true })

/** Where the open service's panel says its port is open on the nodes. */
export const address = (page: Page) => page.getByRole('region', { name: 'Open on every node' }).getByRole('link').first().getAttribute('href')

/** Confirms a dialog, which closes once what it asks for has started, and stays to say why when it hasn't. */
export async function confirm(page: Page, title: string, button: string) {
  const dialog = page.getByRole('dialog', { name: title })
  await dialog.getByRole('button', { name: button }).click()
  await expect(dialog).toBeHidden()
}
