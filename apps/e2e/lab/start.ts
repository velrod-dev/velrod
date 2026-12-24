// Runs the Velrod in dist with a new Postgres and Kubernetes cluster in Docker, until it's stopped, which removes them
import { spawn } from 'node:child_process'
import { randomBytes } from 'node:crypto'
import { mkdirSync, openSync } from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { address, docker, logs, name, nodes, run } from './lab.ts'

const lab = import.meta.dirname
const velrod = path.resolve(lab, '../../../dist/apps/server/velrod')
const postgres = `${name}-postgres`
// Its own, so the one in ~/.kube stays as it is
const kubeconfig = path.join(tmpdir(), `${name}.kubeconfig`)

// The release the Dockerfile's node image is made for
const kind = (...args: string[]) =>
  run('go', ['run', 'sigs.k8s.io/kind@v0.33.0', ...args, '--name', name, '--kubeconfig', kubeconfig])
const kubectl = (...args: string[]) =>
  docker('exec', nodes.controlPlane, 'kubectl', '--kubeconfig', '/etc/kubernetes/admin.conf', ...args)

const takeDown = () => Promise.all([docker('rm', '--force', '--volumes', postgres), kind('delete', 'cluster')])

// Starts Postgres, its data in memory, and returns where it listens
async function startPostgres() {
  await docker('build', '--target', 'postgres', '--tag', postgres, lab)
  await docker('run', '--detach', '--name', postgres, '--env', 'POSTGRES_PASSWORD=velrod', '--tmpfs', '/var/lib/postgresql',
    '--publish', '127.0.0.1::5432', postgres)
  // Over TCP, which it takes only once it has made its database
  await docker('exec', postgres, 'sh', '-c', 'until pg_isready --host 127.0.0.1; do sleep 0.2; done')
  return docker('port', postgres, '5432/tcp')
}

// Starts the cluster, and returns once its nodes are Ready
async function startCluster() {
  console.log('Building the node image')
  await docker('build', '--target', 'node', '--tag', `${name}-node`, lab)
  console.log('Making the cluster')
  await kind('create', 'cluster', '--image', `${name}-node`, '--config', path.join(lab, 'kind.yaml'))
  await Promise.all(
    Object.values(nodes).map((node) => docker('exec', node, 'ctr', '--namespace', 'k8s.io', 'images', 'import', '/kind/cilium.tar')),
  )
  await kubectl('apply', '--filename', '/kind/cilium.yaml')
  await kubectl('wait', 'nodes', '--all', '--for', 'condition=Ready', '--timeout', '3m')
}

const stopped = new AbortController()
function start(part: 'api' | 'worker', env: NodeJS.ProcessEnv) {
  const log = path.join(logs, `${part}.log`)
  const child = spawn(velrod, [part], {
    env,
    stdio: ['ignore', 'ignore', openSync(log, 'w')],
    signal: stopped.signal,
    // At once, rather than finish jobs whose cluster and database are going too
    killSignal: 'SIGKILL',
  })
  // Nothing works without it
  child.on('error', stop)
  child.on('exit', (code) => void stop(`velrod ${part} stopped, with exit code ${code}. Its log is ${log}.`))
}

const starting: Promise<unknown>[] = []
async function stop(why?: unknown) {
  // Whatever was under way fails as it's cut short, which is no reason of its own
  if (stopped.signal.aborted) return
  stopped.abort()
  if (why) console.error(why)
  // What's still being made can be removed only once it's there
  await Promise.allSettled(starting)
  await takeDown()
  process.exit(why ? 1 : 0)
}
process.on('SIGTERM', () => void stop())
process.on('SIGINT', () => void stop())

try {
  mkdirSync(logs, { recursive: true })
  await takeDown()
  const database = startPostgres()
  starting.push(database, startCluster())
  await Promise.all(starting)
  // Over whatever .env has for development, whose database this never touches
  const env = {
    ...process.env,
    DATABASE_URL: `postgres://postgres:velrod@${await database}/postgres?sslmode=disable`,
    VELROD_ENCRYPTION_KEY: randomBytes(32).toString('base64'),
    VELROD_ADDR: address,
  }
  await run(velrod, ['migrate', 'up'], env)
  // Last, as Velrod answering is what says that the lab is up
  start('api', env)
  start('worker', env)
  console.log(`Velrod is at https://${address}`)
} catch (err) {
  await stop(err)
}
