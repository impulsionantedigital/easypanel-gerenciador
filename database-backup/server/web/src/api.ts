import type {
  Agent, CreatedAgent, Dashboard, Job, JobFilter, RestoreRequest, Target, TargetUpdate, TargetUpdated,
} from './types'

export class ApiError extends Error {
  status: number
  constructor(status: number, message: string) {
    super(message)
    this.status = status
  }
}

let onUnauthorized: () => void = () => {}
export function setUnauthorizedHandler(fn: () => void) {
  onUnauthorized = fn
}

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  const init: RequestInit = { method, credentials: 'same-origin' }
  if (method !== 'GET') {
    init.headers = { 'Content-Type': 'application/json' }
    init.body = body === undefined ? undefined : JSON.stringify(body)
  }
  let res: Response
  try {
    res = await fetch(path, init)
  } catch {
    throw new ApiError(0, 'Falha de rede: não foi possível contatar o servidor')
  }
  if (!res.ok) {
    let msg = `Erro ${res.status}`
    try {
      const j = await res.json()
      if (j && typeof j.error === 'string') msg = j.error
    } catch {
      /* corpo não é JSON */
    }
    if (res.status === 401 && path !== '/api/login') onUnauthorized()
    throw new ApiError(res.status, msg)
  }
  if (res.status === 204) return undefined as T
  return (await res.json()) as T
}

export function jobsQuery(f: JobFilter): string {
  const p = new URLSearchParams()
  for (const [k, v] of Object.entries(f)) {
    if (v !== undefined && v !== '') p.set(k, String(v))
  }
  const s = p.toString()
  return s ? `?${s}` : ''
}

export const downloadUrl = (jobId: number) => `/api/admin/jobs/${jobId}/download`

export const api = {
  login: (user: string, password: string) => request<{ user: string }>('POST', '/api/login', { user, password }),
  logout: () => request<void>('POST', '/api/logout', {}),
  me: () => request<{ user: string }>('GET', '/api/me'),
  agents: () => request<Agent[]>('GET', '/api/admin/agents'),
  createAgent: (name: string) => request<CreatedAgent>('POST', '/api/admin/agents', { name }),
  revokeAgent: (id: number) => request<void>('POST', `/api/admin/agents/${id}/revoke`, {}),
  targets: () => request<Target[]>('GET', '/api/admin/targets'),
  updateTarget: (id: number, u: TargetUpdate) => request<TargetUpdated>('PUT', `/api/admin/targets/${id}`, u),
  runTarget: (id: number) => request<Job>('POST', `/api/admin/targets/${id}/run`, {}),
  jobs: (f: JobFilter) => request<Job[]>('GET', `/api/admin/jobs${jobsQuery(f)}`),
  job: (id: number) => request<Job>('GET', `/api/admin/jobs/${id}`),
  restore: (id: number, r: RestoreRequest) => request<Job>('POST', `/api/admin/jobs/${id}/restore`, r),
  dashboard: () => request<Dashboard>('GET', '/api/admin/dashboard'),
}
