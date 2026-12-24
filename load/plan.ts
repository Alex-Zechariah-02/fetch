// The parts of the k6 load run that need no k6: reading a duration setting and
// building the class cycle of a mix. run.js uses them, and the client suite
// tests them.

// seconds reads one duration setting, whole seconds such as 90s.
export function seconds(name: string, value: string): number {
  if (!/^\d+s$/.test(value)) throw new Error(`${name} ${value}: use whole seconds, as 90s`)
  return Number(value.slice(0, -1))
}

// cycle returns the kinds of one round of a mix: smooth weighted round-robin
// over the shares (in quarters of a percent), so each class recurs at even
// intervals instead of in runs.
export function cycle<Kind extends { class: string; path: string; share: number }>(kinds: Kind[]): Kind[] {
  const entries = kinds.map((kind) => ({ kind, weight: kind.share * 4, credit: 0 }))
  for (const { kind, weight } of entries) {
    if (!Number.isInteger(weight) || weight < 1) throw new Error(`mix class ${kind.class} (${kind.path}): share ${kind.share} is not a positive multiple of 0.25`)
  }
  const total = entries.reduce((sum, { weight }) => sum + weight, 0)
  if (total !== 400) throw new Error(`mix shares sum to ${total / 4}, not 100`)
  return Array.from({ length: total }, () => {
    for (const entry of entries) entry.credit += entry.weight
    const best = entries.reduce((most, entry) => (entry.credit > most.credit ? entry : most))
    best.credit -= total
    return best.kind
  })
}
