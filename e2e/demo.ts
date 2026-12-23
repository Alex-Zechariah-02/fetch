// Drives one demonstration for the browser suites: setup, demo run started
// and stopped within deadlines, demo tool commands and each service's
// receipts and state through its control listener.
import { spawn, spawnSync, type ChildProcessWithoutNullStreams } from 'node:child_process'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { controls, temporaryDir } from './backend'
import { count, field, flag, list, optional, text } from './json'

const exe = process.platform === 'win32' ? '.exe' : ''

// The run command stops each child within 12 s, one after another.
const stopWait = 60_000

function exitOf(child: ChildProcessWithoutNullStreams, wait: number): Promise<boolean> {
  if (child.exitCode !== null || child.signalCode !== null) return Promise.resolve(true)
  return new Promise((resolve) => {
    const timer = setTimeout(() => resolve(false), wait)
    child.once('exit', () => {
      clearTimeout(timer)
      resolve(true)
    })
  })
}

// The first administrator of a deployment that setup creates (upAdmin in cmd/demo).
export const administrator = 'root'

export interface Receipt {
  seq: number
  request_id: string
  generation: string
  method: string
  target: string
  status: number
  effect?: string
  subject?: string
  roles?: string
  internal?: boolean
}

function receipt(value: unknown): Receipt {
  return {
    seq: count(value, 'seq'),
    request_id: text(value, 'request_id'),
    generation: text(value, 'generation'),
    method: text(value, 'method'),
    target: text(value, 'target'),
    status: count(value, 'status'),
    effect: optional(value, 'effect', text),
    subject: optional(value, 'subject', text),
    roles: optional(value, 'roles', text),
    internal: optional(value, 'internal', flag),
  }
}

export class Demo {
  readonly dir: string
  private process: ChildProcessWithoutNullStreams | null = null
  private output = ''
  pids: Record<string, number> = {}

  constructor(
    readonly bin: string,
    readonly web: string,
  ) {
    const parent = temporaryDir('demo-e2e-')
    this.dir = join(parent, 'demo')
  }

  // No timeout: each demo tool command reads or writes local files and ends on its own.
  private tool(...args: string[]) {
    return spawnSync(join(this.bin, 'demo' + exe), args, { encoding: 'utf8' })
  }

  // setup creates the demonstration directory and returns the first
  // administrator's enrolment secret, which is never printed by the tests.
  setup(): string {
    const result = this.tool('setup', '-dir', this.dir, '-web', this.web, '-gateway', join(this.bin, 'apiward' + exe))
    if (result.status !== 0) throw new Error(`setup failed: ${result.stderr}`)
    return enrolmentSecret(result.stdout)
  }

  // start runs the demonstration with the normal gateway, or with the
  // fault-injection gateway and one named fault, which the run command's
  // processes inherit through the environment. With armed, the fault applies
  // only while that file exists, so a test can start it and end it while
  // the gateway runs.
  async start(options: { fault?: string; armed?: string } = {}): Promise<void> {
    const gateway = options.fault ? 'apiward-fault' : 'apiward'
    const env = { ...process.env }
    delete env.GATEWAY_FAULT
    delete env.GATEWAY_FAULT_ARMED
    if (options.fault) env.GATEWAY_FAULT = options.fault
    if (options.armed) env.GATEWAY_FAULT_ARMED = options.armed
    const child = spawn(
      join(this.bin, 'demo' + exe),
      ['run', '-dir', this.dir, '-web', this.web, '-gateway', join(this.bin, gateway + exe), '-services', join(this.bin, 'services' + exe), '-accounts', join(this.bin, 'accounts' + exe), '-stdin'],
      { stdio: 'pipe', env },
    )
    this.process = child
    this.output = ''
    child.stdout.setEncoding('utf8')
    child.stderr.setEncoding('utf8')
    // All output is kept: a run prints little, and a failure quotes it whole.
    child.stdout.on('data', (chunk: string) => (this.output += chunk))
    child.stderr.on('data', (chunk: string) => (this.output += chunk))
    // The processes start one after another; 60 s allows a slow runner, polled every 25 ms.
    const deadline = Date.now() + 60_000
    while (!this.output.includes('gateway   process')) {
      if (child.exitCode !== null || child.signalCode !== null) throw new Error(`demo run exited: ${this.output}`)
      if (Date.now() > deadline) {
        await this.stop().catch(() => undefined)
        throw new Error(`demo run not ready: ${this.output}`)
      }
      await new Promise((r) => setTimeout(r, 25))
    }
    this.pids = {}
    for (const match of this.output.matchAll(/^\s+(\w+)\s+process (\d+)$/gm)) {
      this.pids[match[1]] = Number(match[2])
    }
  }

  // stop closes the run command's input, which stops it and every process
  // it started. A run still alive after the wait is killed and reported.
  async stop(): Promise<void> {
    const child = this.process
    if (!child) return
    this.process = null
    if (child.exitCode !== null || child.signalCode !== null) return
    child.stdin.end()
    if (await exitOf(child, stopWait)) return
    child.kill('SIGKILL')
    await exitOf(child, 5_000)
    throw new Error(`demo run did not stop within ${stopWait / 1000} s and was killed; its processes may remain: ${this.output}`)
  }

  log(): string {
    return this.output
  }

  // 15 minutes by default, the lifetime of a token from Fetch Accounts.
  token(subject: string, ttl = '15m'): string {
    const result = this.tool('token', '-dir', this.dir, '-subject', subject, '-ttl', ttl)
    if (result.status !== 0) throw new Error(`token failed: ${result.stderr}`)
    return result.stdout.trim()
  }

  // events returns the gateway's request events, each as a field map: one request's,
  // or the newest 1000, more than any one test sends.
  events(requestId?: string): Record<string, string>[] {
    const args = ['events', '-dir', this.dir, ...(requestId ? ['-request', requestId] : ['-last', '1000'])]
    const result = this.tool(...args)
    if (result.status !== 0) throw new Error(`events failed: ${result.stderr}`)
    return result.stdout
      .split('\n')
      .filter((line) => line.trim() !== '')
      .map((line) => Object.fromEntries(line.split(' ').map((field) => field.split(/=(.*)/s).slice(0, 2) as [string, string])))
  }

  // Read whole: the demonstration's files are small text files the run itself writes.
  file(name: string): string {
    return readFileSync(join(this.dir, name), 'utf8')
  }

  path(name: string): string {
    return join(this.dir, name)
  }

  private async control(service: string, method: string, path: string): Promise<unknown> {
    const response = await fetch(controls[service] + path, {
      method,
      headers: { Authorization: `Bearer ${this.file('service.secret').trim()}` },
    })
    if (!response.ok) throw new Error(`service ${service} ${path}: ${response.status}`)
    const answered = response.headers.get('x-service')
    if (answered !== service) throw new Error(`service ${service} ${path}: ${answered} answered`)
    const body: unknown = await response.json()
    return body
  }

  async receipts(service: string): Promise<Receipt[]> {
    return list(await this.control(service, 'GET', '/receipts'), 'receipts').map(receipt)
  }

  async state(service: string): Promise<{ service: string; sha256: string; data: unknown }> {
    const state = await this.control(service, 'GET', '/state')
    return { service: text(state, 'service'), sha256: text(state, 'sha256'), data: field(state, 'data') }
  }

  // counts returns each service's receipts of requests from outside the
  // services; calls between services, such as Orders naming itself to
  // Inventory at start, are left out.
  async counts(): Promise<Record<string, number>> {
    const counts: Record<string, number> = {}
    for (const service of Object.keys(controls)) counts[service] = (await this.receipts(service)).filter((receipt) => !receipt.internal).length
    return counts
  }
}

export function enrolmentSecret(output: string): string {
  const line = output.split('\n').find((l) => l.startsWith('enrolment secret for '))
  const secret = line?.slice(line.lastIndexOf(': ') + 2).trim()
  if (!secret) throw new Error('no enrolment secret in the command output')
  return secret
}

