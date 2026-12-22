export type EnvParse = { variables: Record<string, string>; errors: string[] }

const keyPattern = /^[A-Za-z_][A-Za-z0-9_]*$/

/**
 * Variables from a .env file, as dotenv reads one: KEY=value lines, an optional `export`, # comments, and values in
 * double quotes, which may span lines and take \n, \r, \" and \\, or in single quotes, taken as they are. A later line wins
 * over an earlier one with the same key. Lines it can't read are listed, by number, in errors.
 */
export function parseEnv(text: string): EnvParse {
  const variables: Record<string, string> = {}
  const errors: string[] = []
  const lines = text.replace(/\r\n?/g, '\n').split('\n')
  for (let i = 0; i < lines.length; i++) {
    // What it ends with is the value's, where that's quoted and goes on to the next line
    const line = lines[i].trimStart()
    if (line === '' || line.startsWith('#')) continue
    const match = /^(?:export\s+)?([^=\s]+)\s*=(.*)$/.exec(line)
    if (!match) {
      errors.push(`Line ${i + 1} isn't KEY=value.`)
      continue
    }
    const [, key, after] = match
    const rest = after.trimStart()
    if (!keyPattern.test(key)) {
      errors.push(`Line ${i + 1}: ${key} isn't a variable name; use letters, digits and underscores, not starting with a digit.`)
      continue
    }
    if (rest.startsWith('"')) {
      // A quoted value runs to its closing quote, on this line or a later one
      let value = rest.slice(1)
      const start = i
      let close = closingQuote(value)
      while (close < 0 && i + 1 < lines.length) {
        value += '\n' + lines[++i]
        close = closingQuote(value)
      }
      if (close < 0) {
        errors.push(`Line ${start + 1}: ${key}'s value has no closing quote.`)
        continue
      }
      variables[key] = value.slice(0, close).replace(/\\(n|r|"|\\)/g, (_, c: string) => (c === 'n' ? '\n' : c === 'r' ? '\r' : c))
    } else if (rest.startsWith("'")) {
      const close = rest.indexOf("'", 1)
      if (close < 0) {
        errors.push(`Line ${i + 1}: ${key}'s value has no closing quote.`)
        continue
      }
      variables[key] = rest.slice(1, close)
    } else {
      // Unquoted, a # after a space starts a comment, even with nothing before it
      variables[key] = after.replace(/\s+#.*$/, '').trim()
    }
  }
  return { variables, errors }
}

// Where a double-quoted value's closing quote is: the first one no backslash escapes
function closingQuote(value: string) {
  for (let i = 0; i < value.length; i++) {
    if (value[i] === '\\') i++
    else if (value[i] === '"') return i
  }
  return -1
}

// Variables as a .env file, by key, quoting each value that needs it so parseEnv reads it back the same
export function formatEnv(variables: Record<string, string>) {
  return Object.keys(variables)
    .toSorted()
    .map((key) => {
      const value = variables[key]
      const plain = /^[^\s"'#\\]*$/.test(value)
      return `${key}=${plain ? value : `"${value.replace(/\\/g, '\\\\').replace(/"/g, '\\"').replace(/\n/g, '\\n').replace(/\r/g, '\\r')}"`}`
    })
    .join('\n')
}
