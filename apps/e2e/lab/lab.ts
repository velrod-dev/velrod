// What the lab is made of, for start.ts and the tests alike
import { execFile } from 'node:child_process'
import { readFile } from 'node:fs/promises'
import path from 'node:path'
import { promisify } from 'node:util'

// Where Velrod listens, clear of one that's running for development
export const address = '127.0.0.1:8743'

// Fixed, so a run finds and removes what one that was killed left behind
export const name = 'velrod-e2e'
export const nodes = { controlPlane: `${name}-control-plane`, worker: `${name}-worker`, spare: `${name}-worker2` }

export const logs = path.resolve(import.meta.dirname, '../logs')

const exec = promisify(execFile)
export const run = async (command: string, args: string[], env = process.env) =>
  (await exec(command, args, { env, maxBuffer: 64 * 1024 * 1024 })).stdout.trim()
export const docker = (...args: string[]) => run('docker', args)

/** The address Velrod, and whoever visits what it deploys, reaches the control plane at. */
export const controlPlaneAddress = () =>
  docker('inspect', '--format', '{{.NetworkSettings.Networks.kind.IPAddress}}', nodes.controlPlane)

/** The code Velrod prints as it starts, for the first admin. */
export async function setupCode() {
  const log = await readFile(path.join(logs, 'api.log'), 'utf8')
  return /setup code code=(\S+)/.exec(log)![1]
}
