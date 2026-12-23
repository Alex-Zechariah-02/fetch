// Builds the programs the browser suites run (the gateway from the APIWard
// checkout beside this repository; the services, Accounts and demo tool from
// this one) from immutable source snapshots, and builds a website folder.
import { spawn, spawnSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import { appendFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join, resolve, sep } from 'node:path'
import { fileURLToPath } from 'node:url'
import { list, text, texts } from './json'
export { adminURL, controls, httpOrigin, offsetPort, siteURL } from './ports'

// The two checkouts, side by side: this repository and APIWard beside it.
export const fetchRoot = resolve(dirname(fileURLToPath(import.meta.url)), '..')
export const apiwardRoot = resolve(fetchRoot, '..', 'apiward')
const checkouts = [
  { name: 'apiward', root: apiwardRoot },
  { name: 'fetch', root: fetchRoot },
]
// The root folders of either checkout that no Go build reads. A snapshot holds everything else, so a new package folder needs no entry.
const outside = ['.github', 'client', 'dashboard', 'deploy', 'docs', 'e2e', 'load', 'openapi']
const inputs = ['.', ...outside.map((folder) => `:(exclude)${folder}`)]
const executable = process.platform === 'win32' ? '.exe' : ''
const temporary: string[] = []

process.on('exit', () => {
  for (const dir of temporary) {
    try {
      rmSync(dir, { recursive: true, force: true })
    } catch {
      // A child may still hold a temporary file; preserve it for inspection.
    }
  }
})

// One folder per build or deployment of this run, all removed when the run's process exits.
export function temporaryDir(prefix: string): string {
  const dir = mkdtempSync(join(tmpdir(), prefix))
  temporary.push(dir)
  return dir
}

// No timeout: git, tar and go run on local folders, and the CI job's time limit stops a hang.
function run(command: string, args: string[], cwd: string): string {
  const result = spawnSync(command, args, { cwd, encoding: 'utf8', env: { ...process.env, GIT_OPTIONAL_LOCKS: '0' } })
  if (result.status !== 0) throw new Error(`${command} ${args.join(' ')}: ${result.stderr || result.stdout || result.error}`)
  return result.stdout
}

function runAsync(command: string, args: string[], cwd: string): Promise<string> {
  return new Promise((resolveDone, rejectDone) => {
    const child = spawn(command, args, { cwd, env: { ...process.env, GIT_OPTIONAL_LOCKS: '0' }, stdio: ['ignore', 'pipe', 'pipe'] })
    let out = ''
    let err = ''
    child.stdout.setEncoding('utf8')
    child.stderr.setEncoding('utf8')
    child.stdout.on('data', (chunk: string) => (out += chunk))
    child.stderr.on('data', (chunk: string) => (err += chunk))
    child.on('error', (error) => rejectDone(new Error(`${command} ${args.join(' ')}: ${error}`)))
    child.on('close', (code) => {
      if (code !== 0) rejectDone(new Error(`${command} ${args.join(' ')}: ${err || out || `exit ${code}`}`))
      else resolveDone(out)
    })
  })
}

function digest(data: string | Buffer): string {
  return createHash('sha256').update(data).digest('hex')
}

interface SourceFile {
  path: string
  sha256: string
}

interface BackendIdentity {
  commits: Record<string, string>
  source: 'head' | 'worktree'
  source_sha256: string
  diff_sha256: string
  files: SourceFile[]
}

// prepare is the body of each suite's Playwright global setup: it builds the
// programs and the web root once per run (concurrently) and names both folders
// in the environment, which every worker inherits. The folders are removed
// when the run's main process exits.
export async function prepare(web: () => string): Promise<void> {
  const binPromise = build()
  let webDir: string
  try {
    webDir = web()
  } catch (err) {
    await binPromise.catch(() => {})
    throw err
  }
  process.env.E2E_BIN = await binPromise
  process.env.E2E_WEB = webDir
}

// prepared returns what prepare built: the programs and the web root every
// deployment of this run shares.
export function prepared(): { bin: string; web: string } {
  const { E2E_BIN: bin, E2E_WEB: web } = process.env
  if (!bin || !web) throw new Error('the global setup has not run (playwright.config.ts globalSetup)')
  return { bin, web }
}

export function gatewayIdentity(): BackendIdentity {
  const parsed: unknown = JSON.parse(readFileSync(join(prepared().bin, 'source.json'), 'utf8'))
  const source = text(parsed, 'source')
  if (source !== 'head' && source !== 'worktree') throw new Error(`source.json names source ${source}`)
  return {
    commits: texts(parsed, 'commits'),
    source,
    source_sha256: text(parsed, 'source_sha256'),
    diff_sha256: text(parsed, 'diff_sha256'),
    files: list(parsed, 'files').map((entry) => ({ path: text(entry, 'path'), sha256: text(entry, 'sha256') })),
  }
}

interface Snapshot {
  commit: string
  diff: string
  files: SourceFile[]
  recheck: () => void
}

// snapshot copies one checkout's inputs into target: its committed files, or
// in worktree mode its working files, and records every file's digest.
function snapshot(checkout: (typeof checkouts)[number], mode: 'head' | 'worktree', target: string): Snapshot {
  const git = (args: string[], cwd = checkout.root) => run('git', ['--no-optional-locks', ...args], cwd)
  const commit = git(['rev-parse', 'HEAD']).trim()
  const diffArgs = ['diff', '--no-ext-diff', '--binary', commit, '--', ...inputs]
  const diff = mode === 'worktree' ? git(diffArgs) : ''
  // git ls-tree takes no exclude pathspec, so the head listing is filtered here.
  const selectedPaths = () => (mode === 'head'
    ? git(['ls-tree', '-rz', '--name-only', commit]).split('\0').filter((path) => !outside.includes(path.split('/')[0]))
    : git(['ls-files', '-z', '--cached', '--others', '--exclude-standard', '--', ...inputs]).split('\0').filter((path) => existsSync(join(checkout.root, path))))
    .filter((path) => path !== '').sort()
  const paths = selectedPaths()
  mkdirSync(target, { recursive: true })
  if (mode === 'head') {
    git(['archive', '--format=tar', '-o', join(target, 'head.tar'), commit, '--', ...inputs])
    run('tar', ['-xf', 'head.tar'], target)
  }
  const files = paths.map((path) => {
    // Read whole: these are source files, each hashed for the build's recorded identity.
    const data = readFileSync(join(mode === 'head' ? target : checkout.root, path))
    if (mode === 'worktree') {
      const copy = join(target, path)
      mkdirSync(dirname(copy), { recursive: true })
      writeFileSync(copy, data)
    }
    return { path: `${checkout.name}/${path}`, sha256: digest(data) }
  })
  const recheck = () => {
    if (mode === 'worktree' && (
      diff !== git(diffArgs) ||
      JSON.stringify(paths) !== JSON.stringify(selectedPaths()) ||
      paths.some((path, i) => digest(readFileSync(join(checkout.root, path))) !== files[i].sha256)
    )) throw new Error(`${checkout.name} source changed during the snapshot; build was refused`)
    if (commit !== git(['rev-parse', 'HEAD']).trim()) throw new Error(`${checkout.name} HEAD changed during the snapshot`)
  }
  return { commit, diff, files, recheck }
}

// Both modes compile an isolated immutable snapshot. The default retains the
// clean committed-source workflow; worktree mode explicitly includes local
// backend changes and records every input file, never just a commit label.
async function build(): Promise<string> {
  const mode = process.env.E2E_BACKEND_SOURCE ?? 'head'
  if (mode !== 'head' && mode !== 'worktree') throw new Error('E2E_BACKEND_SOURCE must be head or worktree')
  if (!existsSync(join(apiwardRoot, 'cmd', 'apiward'))) throw new Error(`${apiwardRoot} is not an APIWard checkout: clone github.com/Alex-Zechariah-02/apiward beside this repository`)
  const source = temporaryDir('gateway-e2e-src-')
  const bin = temporaryDir('gateway-e2e-bin-')
  const snapshots = checkouts.map((checkout) => snapshot(checkout, mode, join(source, checkout.name)))
  for (const taken of snapshots) taken.recheck()
  const files = snapshots.flatMap((taken) => taken.files)
  const identity: BackendIdentity = {
    commits: Object.fromEntries(checkouts.map((checkout, i) => [checkout.name, snapshots[i].commit])),
    source: mode,
    source_sha256: digest(JSON.stringify(files)),
    diff_sha256: digest(snapshots.map((taken) => taken.diff).join('')),
    files,
  }
  // Compile the gateway, its fault-injection variant, and the three Fetch programs concurrently.
  const builds = [
    { dir: 'apiward', args: ['build', '-trimpath', '-o', join(bin, 'apiward' + executable), './cmd/apiward'] },
    { dir: 'apiward', args: ['build', '-trimpath', '-tags', 'faultinject', '-o', join(bin, 'apiward-fault' + executable), './cmd/apiward'] },
    { dir: 'fetch', args: ['build', '-trimpath', '-o', bin + sep, './cmd/services', './cmd/accounts', './cmd/demo'] },
  ]
  try {
    // Wait for every build to settle before finally removes source, so a
    // failing build never deletes files while sibling go builds still read them.
    const results = await Promise.allSettled(builds.map((item) => runAsync('go', item.args, join(source, item.dir))))
    const failures = results.filter((r): r is PromiseRejectedResult => r.status === 'rejected').map((r) => String(r.reason))
    if (failures.length > 0) throw new Error(failures.join('\n'))
    writeFileSync(join(bin, 'source.json'), JSON.stringify(identity, null, 2))
    // One line per build, only when a run asks for evidence; the suite builds once per run.
    if (process.env.E2E_EVIDENCE) appendFileSync(process.env.E2E_EVIDENCE, JSON.stringify({ kind: 'backend-build', ...identity }) + '\n')
    return bin
  } finally {
    rmSync(source, { recursive: true, force: true })
  }
}

// buildApplication builds the website in folder (an absolute path) for
// production and returns its dist folder.
export function buildApplication(folder: string): string {
  // Through a shell so npm resolves on every platform; as with run, the CI job's time limit stops a hang.
  const shell = (command: string, env: NodeJS.ProcessEnv = process.env) => {
    const result = spawnSync(command, { cwd: folder, encoding: 'utf8', shell: true, env })
    if (result.status !== 0) throw new Error(`${command}: ${result.stderr || result.stdout || result.error}`)
  }
  // npm ci only for a fresh checkout, as in CI; a local run reuses its installed packages.
  if (!existsSync(join(folder, 'node_modules'))) shell('npm ci --prefer-offline --no-audit --no-fund')
  // A Vite dev server started earlier in this process sets NODE_ENV to
  // development, which would make this a development build of React.
  shell('npm run build', { ...process.env, NODE_ENV: 'production' })
  return join(folder, 'dist')
}
