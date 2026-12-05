// Checked reads of parsed JSON for the browser suites (the shop's and the
// Dashboard's): a reply or a file is parsed as unknown, and each field a test
// uses is taken only when it has the expected type, so a changed shape fails
// where it is read instead of flowing on under a type it does not have.

// object returns value when it is a JSON object (not null, not an array).
export function object(value: unknown, where = 'value'): object {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) throw new Error(`${where} is not a JSON object`)
  return value
}

// field returns the value at path, each step a key of a JSON object.
export function field(value: unknown, ...path: string[]): unknown {
  let current: unknown = value
  for (const [index, key] of path.entries()) {
    const holder = object(current, path.slice(0, index).join('.') || 'value')
    if (!Object.prototype.hasOwnProperty.call(holder, key)) throw new Error(`${path.slice(0, index + 1).join('.')} is missing`)
    current = Object.getOwnPropertyDescriptor(holder, key)?.value
  }
  return current
}

export function text(value: unknown, ...path: string[]): string {
  const found = field(value, ...path)
  if (typeof found !== 'string') throw new Error(`${path.join('.')} is not a string`)
  return found
}

export function count(value: unknown, ...path: string[]): number {
  const found = field(value, ...path)
  if (typeof found !== 'number') throw new Error(`${path.join('.')} is not a number`)
  return found
}

export function flag(value: unknown, ...path: string[]): boolean {
  const found = field(value, ...path)
  if (typeof found !== 'boolean') throw new Error(`${path.join('.')} is not a boolean`)
  return found
}

export function list(value: unknown, ...path: string[]): unknown[] {
  const found = field(value, ...path)
  if (!Array.isArray(found)) throw new Error(`${path.join('.')} is not a list`)
  return found
}

// texts returns a JSON object whose every value is a string.
export function texts(value: unknown, ...path: string[]): Record<string, string> {
  const holder = object(field(value, ...path), path.join('.') || 'value')
  return Object.fromEntries(Object.keys(holder).map((key) => [key, text(holder, key)]))
}

// optional reads the field key with read, or gives undefined when the object
// has no such key or holds null there.
export function optional<T>(value: unknown, key: string, read: (holder: unknown, key: string) => T): T | undefined {
  const holder = object(value)
  if (!Object.prototype.hasOwnProperty.call(holder, key) || field(holder, key) === null) return undefined
  return read(holder, key)
}
