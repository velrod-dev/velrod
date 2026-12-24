// Runs the Velrod in dist with a new Postgres and Kubernetes cluster in Docker, until it's stopped, which removes them
import { execFile, spawn, type ChildProcess } from 'node:child_process'
import { randomBytes } from 'node:crypto'
import { createWriteStream, existsSync, mkdirSync } from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { createInterface } from 'node:readline'
import { setTimeout as sleep } from 'node:timers/promises'
import { promisify } from 'node:util'

const lab = import.meta.dirname
const velrod = path.resolve(lab, '../../../dist/apps/server/velrod')
const logs = path.resolve(lab, '../logs')

// Fixed, so a run finds and removes what one that was killed left behind
const name = 'velrod-e2e'
const postgres = `${name}-postgres`
const nodes = { controlPlane: `${name}-control-plane`, worker: `${name}-worker` }
// Its own, so the one in ~/.kube stays as it is
const kubeconfig = path.join(tmpdir(), `${name}.kubeconfig`)

const exec = promisify(execFile)
const run = async (command: string, args: string[], env = process.env) =>
  (await exec(command, args, { env, maxBuffer: 64 * 1024 * 1024 })).stdout.trim()
const docker = (...args: string[]) => run('docker', args)
// The release the Dockerfile's node image is made for
const kind = (...args: string[]) => run('go', ['run', 'sigs.k8s.io/kind@v0.33.0', ...args])
const kubectl = (...args: string[]) =>
  docker('exec', nodes.controlPlane, 'kubectl', '--kubeconfig', '/etc/kubernetes/admin.conf', ...args)

// Does a step, saying how long it took
async function step<T>(what: string, work: () => Promise<T>) {
  const from = performance.now()
  const result = await work()
  console.log(`${what} (${((performance.now() - from) / 1000).toFixed(1)}s)`)
  return result
}

const takeDown = () =>
  Promise.all([docker('rm', '--force', '--volumes', postgres), kind('delete', 'cluster', '--name', name, '--kubeconfig', kubeconfig)])

// Starts Postgres, its data in memory, and returns where it listens
async function startPostgres() {
  await docker('build', '--target', 'postgres', '--tag', postgres, lab)
  await docker('run', '--detach', '--name', postgres, '--env', 'POSTGRES_PASSWORD=velrod', '--tmpfs', '/var/lib/postgresql',
    '--publish', '127.0.0.1::5432', postgres)
  // Over TCP, which it takes only once it has made its database
  while (!(await docker('exec', postgres, 'pg_isready', '--host', '127.0.0.1').catch(() => ''))) await sleep(200)
  return docker('port', postgres, '5432/tcp')
}

// Starts the cluster, with its nodes Ready, and returns the control plane's address
async function startCluster() {
  await step('Node image built', () => docker('build', '--target', 'node', '--tag', `${name}-node`, lab))
  await step('Cluster made', () =>
    kind('create', 'cluster', '--name', name, '--image', `${name}-node`, '--config', path.join(lab, 'kind.yaml'), '--kubeconfig', kubeconfig),
  )
  await step('Nodes Ready', async () => {
    await Promise.all(
      Object.values(nodes).map((node) => docker('exec', node, 'ctr', '--namespace', 'k8s.io', 'images', 'import', '/kind/cilium.tar')),
    )
    await kubectl('apply', '--filename', '/kind/cilium.yaml')
    await kubectl('wait', 'nodes', '--all', '--for', 'condition=Ready', '--timeout', '3m')
  })
  return docker('inspect', '--format', '{{.NetworkSettings.Networks.kind.IPAddress}}', nodes.controlPlane)
}

// Starts one of Velrod's processes, its output kept in logs, and returns what it logs that matches said
const running: ChildProcess[] = []
function start(process: 'api' | 'worker', env: NodeJS.ProcessEnv, said: RegExp) {
  const child = spawn(velrod, [process], { env, stdio: ['ignore', 'ignore', 'pipe'] })
  running.push(child)
  child.stderr.pipe(createWriteStream(path.join(logs, `${process}.log`)))
  return new Promise<string>((resolve, reject) => {
    child.on('exit', (code) => {
      reject(new Error(`velrod ${process} stopped, with exit code ${code}. Its log is in ${logs}.`))
      // Nothing works without it, even once it had started
      void stop(1)
    })
    createInterface(child.stderr).on('line', (line) => {
      const match = said.exec(line)
      if (match) resolve(match[1] ?? line)
    })
  })
}

async function startVelrod(address: string) {
  // Over whatever .env has for development, whose database this never touches
  const env = {
    ...process.env,
    DATABASE_URL: `postgres://postgres:velrod@${address}/postgres?sslmode=disable`,
    VELROD_ENCRYPTION_KEY: randomBytes(32).toString('base64'),
  }
  await run(velrod, ['migrate', 'up'], env)
  const [setupCode] = await Promise.all([start('api', env, /setup code code=(\S+)/), start('worker', env, /worker started/)])
  return setupCode
}

let stopping = false
async function stop(code: number) {
  if (stopping) return
  stopping = true
  for (const child of running) child.kill()
  await takeDown()
  process.exit(code)
}
process.on('SIGTERM', () => void stop(0))
process.on('SIGINT', () => void stop(0))

try {
  if (!existsSync(velrod)) throw new Error(`There's no Velrod at ${velrod}. Build it with pnpm nx build @velrod/server.`)
  mkdirSync(logs, { recursive: true })
  await takeDown()
  const [setupCode, controlPlane] = await Promise.all([startPostgres().then(startVelrod), startCluster()])
  // The line playwright.config.ts waits for, and reads these from
  console.log(`VELROD_SETUP_CODE=${setupCode} VELROD_CONTROL_PLANE=${controlPlane}`)
} catch (err) {
  // Stopping cuts whatever was under way short, which is no error
  if (!stopping) console.error(err)
  await stop(1)
}
