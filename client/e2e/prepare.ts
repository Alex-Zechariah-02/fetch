// The suite's Playwright global setup: builds the programs and the web root
// once, before any worker starts, for every deployment of the run to share.
import { prepare } from '../../e2e/backend'
import { webRoot } from './env'

export default async function setup(): Promise<void> {
  await prepare(webRoot)
}
