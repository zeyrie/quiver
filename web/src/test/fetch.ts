import { vi } from 'vitest'

// The network boundary for tests: stubs globalThis.fetch so the real API client and the real router run against
// canned answers. Nothing above fetch is faked.

export interface HandlerRequest {
  method: string
  path: string
  params: Record<string, string>
  query: URLSearchParams
  headers: Headers
  text: string
  json(): any
}

export type Handler = (req: HandlerRequest) => Response | Promise<Response>

export interface Call {
  method: string
  path: string
  text: string
  headers: Headers
}

export interface MockApi {
  calls: Call[]
}

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

const problem = (status: number, code: string, detail: string) =>
  new Response(JSON.stringify({ status, code, detail, title: code }), {
    status,
    headers: { 'Content-Type': 'application/problem+json' },
  })

const bytes = (u8: Uint8Array, status = 200) =>
  new Response(u8.slice().buffer as ArrayBuffer, { status, headers: { 'Content-Type': 'application/octet-stream' } })

export { json, problem, bytes }

// What every signed-in page needs, overridable per test.
const defaults: Record<string, Handler> = {
  'GET /api/v1/auth/state': () => json({ stage: 'active' }),
  'GET /api/v1/me': () =>
    json({
      id: '00000000-0000-0000-0000-000000000001',
      username: 'ann',
      display_name: 'Ann',
      email: 'ann@example.com',
      role: 'owner',
    }),
  'GET /api/v1/meta': () => json({ version: 'dev', commit: 'none' }),
}

// 'POST /api/v1/instructions/:slug/versions' → a pattern over the path after /api/v1.
function compile(key: string): { method: string; pattern: RegExp; names: string[] } {
  const space = key.indexOf(' ')
  const method = key.slice(0, space).toUpperCase()
  const path = key.slice(space + 1)
  const names: string[] = []
  const pattern = new RegExp(
    '^' +
      path.replace(/:([A-Za-z0-9_]+)/g, (_, name: string) => {
        names.push(name)
        return '([^/]+)'
      }) +
      '$',
  )
  return { method, pattern, names }
}

/**
 * Stubs fetch with the given routes (and the defaults for sign-in state, me and meta). A request that matches no
 * route throws with its method and path, so a test fails loudly instead of hitting the network.
 */
export function mockApi(routes: Record<string, Handler>): MockApi {
  // Test routes override the defaults for the same method and path.
  const merged = { ...defaults, ...routes }
  const compiled = Object.entries(merged).map(([key, handler]) => ({ ...compile(key), handler }))
  const mock: MockApi = { calls: [] }
  vi.stubGlobal('fetch', async (input: RequestInfo | URL, init?: RequestInit) => {
    const request = input instanceof Request ? input : new Request(input, init)
    const url = new URL(request.url, 'http://localhost')
    const method = request.method.toUpperCase()
    const path = url.pathname
    const text = method === 'GET' || method === 'HEAD' ? '' : await request.text()
    const headers = request.headers
    mock.calls.push({ method, path, text, headers })
    const route = compiled.find((r) => r.method === method && r.pattern.test(path))
    if (!route) throw new Error(`unexpected request: ${method} ${path}`)
    const match = route.pattern.exec(path)!
    const params: Record<string, string> = {}
    route.names.forEach((name, i) => {
      params[name] = decodeURIComponent(match[i + 1])
    })
    return route.handler({
      method,
      path,
      params,
      query: url.searchParams,
      headers,
      text,
      json: () => JSON.parse(text),
    })
  })
  return mock
}
