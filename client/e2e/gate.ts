// A latch for the answers a test holds back in the browser: a route waits for
// opened, and the test or its cleanup calls open, once or more.

export function gate() {
  let open = () => {}
  const opened = new Promise<void>((done) => { open = done })
  return { opened, open: () => open() }
}
