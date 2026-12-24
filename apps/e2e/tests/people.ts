import path from 'node:path'

/** The first admin, whom setup.ts creates, and where it keeps their sign-in for the other tests to start with. */
export const admin = {
  name: 'Ada Admin',
  email: 'ada@example.com',
  password: 'quietly orbiting tangerine',
  storageState: path.resolve(import.meta.dirname, '../.auth/admin.json'),
}

/** Whoever isn't signed in. */
export const noOne = { storageState: { cookies: [], origins: [] } }
