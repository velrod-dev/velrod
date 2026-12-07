import type { Problem } from './api.gen'

// An error response from the API, with the RFC 9457 problem details it sent, if any
export class ApiError<P = Problem> extends Error {
  readonly status: number
  readonly problem: P | undefined

  constructor(status: number, problem: P | undefined, message: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.problem = problem
  }
}

// Orval types each operation's errors with this, from the error responses in the contract
export type ErrorType<P> = ApiError<P>

// Every generated request goes through here, so a non-2xx response always throws an ApiError
export async function apiFetch<T>(url: string, init: RequestInit): Promise<T> {
  const res = await fetch(url, init)
  const text = [204, 205, 304].includes(res.status) ? '' : await res.text()
  // Covers application/json and application/problem+json; text bodies stay text
  const isJSON = res.headers.get('content-type')?.includes('json') ?? false
  let data: unknown = text
  if (isJSON && text) {
    try {
      data = JSON.parse(text)
    } catch (err) {
      // A proxy's error page can claim to be JSON; its status still says what went wrong
      if (res.ok) throw err
    }
  }

  if (!res.ok) {
    const problem = isJSON && typeof data === 'object' ? (data as Problem) : undefined
    const message = problem?.detail ?? problem?.title ?? `Request failed with status ${res.status}`
    throw new ApiError(res.status, problem, message)
  }
  return { data, status: res.status, headers: res.headers } as T
}

type Success<R> = Extract<R, { status: 200 | 201 | 202 }>

// A generated response also lists the error bodies, but apiFetch throws on those, so one that resolved is a success
export function successData<R extends { status: number; data: unknown }>(res: R): Success<R>['data'] {
  return (res as Success<R>).data
}
