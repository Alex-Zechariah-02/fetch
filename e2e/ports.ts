// Shared by development configuration and real-backend browser helpers only.
// topology.json lists the demo tool's own addresses; a test of cmd/demo compares
// the file with the tool.
import topology from './topology.json' with { type: 'json' }

export function offsetPort(base: number): number {
  const value = process.env.EAT_PORT_OFFSET ?? ''
  if (value && !/^\d+$/.test(value)) throw new Error('EAT_PORT_OFFSET must be a nonnegative decimal integer')
  const port = base + Number(value)
  if (!Number.isSafeInteger(port) || port > 65535) throw new Error('EAT_PORT_OFFSET exceeds the available port range')
  return port
}

export function httpOrigin(host: string, base: number): string {
  return `http://${host}:${offsetPort(base)}`
}

function originOf(address: string): string {
  const { hostname, port } = new URL(`http://${address}`)
  return httpOrigin(hostname, Number(port))
}

// EAT_PORT_OFFSET moves the demo addresses all together.
export const adminURL = originOf(topology.admin)
export const siteURL = originOf(topology.data)
export const controls: Record<string, string> = Object.fromEntries(
  topology.services.map(({ name, control }) => [name, originOf(control)]),
)

// The data plane serves the app's page and every asset under this content policy
// (sitePolicy in cmd/demo): only the app's own scripts, styles, images and connections.
export const uiPolicy =
  "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

export function developmentPort(defaultPort: number): number {
  const value = process.env.E2E_DEV_PORT
  if (value === undefined) return defaultPort
  const port = Number(value)
  if (!/^\d+$/.test(value) || !Number.isInteger(port) || port < 1 || port > 65535) throw new Error('E2E_DEV_PORT must be a valid port')
  return port
}
