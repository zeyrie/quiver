import createClient from 'openapi-fetch'

import type { paths } from './schema'

// Every request goes through this client. Its types come from api/openapi.yaml (`task gen`).
// `fetch` is looked up late so tests can stub globalThis.fetch after this module loads; `baseUrl` is absolute
// because Node's Request rejects relative URLs (in the browser it is the same origin as a relative one).
export const api = createClient<paths>({
  baseUrl: new URL('/api/v1', globalThis.location?.origin ?? 'http://localhost').href,
  credentials: 'same-origin',
  fetch: (input: Request) => globalThis.fetch(input),
})

/** An error answer of the API (RFC 9457 problem+json). */
export class ApiError extends Error {
  readonly code: string
  readonly status: number

  constructor(code: string, status: number, message: string) {
    super(message)
    this.name = 'ApiError'
    this.code = code
    this.status = status
  }
}

interface Answer<T> {
  data?: T
  error?: unknown
  response: Response
}

/** The body of a successful answer, or an ApiError made from the problem the server answered with. */
export async function answer<T>(request: Promise<Answer<T>>): Promise<T> {
  const { data, error, response } = await request
  if (response.ok) return data as T
  throw problemOf(error, response.status)
}

export function problemOf(error: unknown, status: number): ApiError {
  if (typeof error !== 'object' || error === null || typeof (error as { code?: unknown }).code !== 'string')
    return new ApiError('internal', status, 'The server answered in a way the console doesn’t understand. Try again.')
  const problem = error as { code: string; detail?: string; title?: string }
  return new ApiError(problem.code, status, problem.detail ?? problem.title ?? problem.code)
}
