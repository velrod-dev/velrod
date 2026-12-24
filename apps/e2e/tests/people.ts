import path from 'node:path'

const auth = path.resolve(import.meta.dirname, '../.auth')

// Where each role's sign-in is kept, for the tests that start signed in
export const signedIn = { admin: path.join(auth, 'admin.json') }

// The first admin, whom tests/setup.ts creates
export const admin = { name: 'Ada Admin', email: 'ada@example.com', password: 'quietly orbiting tangerine' }
