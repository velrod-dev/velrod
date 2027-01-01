import { createHash, createHmac } from 'node:crypto'

export type Key = { id: string; secret: string }

const hmac = (key: string | Buffer, text: string) => createHmac('sha256', key).update(text).digest()

/** A link that does one thing to a file of a bucket with no other login, signed as S3 clients do, for its host alone. */
export function signed(method: 'GET' | 'PUT', file: string, { id, secret }: Key) {
  const url = new URL(file)
  const now = new Date().toISOString().replace(/[-:]|\.\d+/g, '')
  const scope = `${now.slice(0, 8)}/auto/s3/aws4_request`
  // In the order of their names, which the signature has them in
  url.search = new URLSearchParams({
    'X-Amz-Algorithm': 'AWS4-HMAC-SHA256',
    'X-Amz-Credential': `${id}/${scope}`,
    'X-Amz-Date': now,
    'X-Amz-Expires': '600',
    'X-Amz-SignedHeaders': 'host',
  }).toString()
  const asked = [method, url.pathname, url.search.slice(1), `host:${url.host}\n`, 'host', 'UNSIGNED-PAYLOAD'].join('\n')
  const text = ['AWS4-HMAC-SHA256', now, scope, createHash('sha256').update(asked).digest('hex')].join('\n')
  const key = scope.split('/').reduce<string | Buffer>(hmac, `AWS4${secret}`)
  url.searchParams.set('X-Amz-Signature', createHmac('sha256', key).update(text).digest('hex'))
  return url.toString()
}
