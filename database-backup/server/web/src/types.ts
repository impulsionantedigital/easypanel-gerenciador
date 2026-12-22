export type DBType = 'mysql' | 'postgres'
export type JobKind = 'backup' | 'restore'
export type JobStatus = 'pending' | 'running' | 'success' | 'failed' | 'expired'

export interface Connection {
  name: string
  type: DBType
  server_version: string
  databases: string[]
  error?: string
}

export interface Agent {
  id: number
  name: string
  online: boolean
  version: string
  last_seen: string | null
  revoked: boolean
  connections: Connection[]
}

export interface CreatedAgent {
  agent: Agent
  token: string
  env: string
}

export interface Target {
  id: number
  agent_id: number
  agent_name: string
  connection: string
  database: string
  db_type: DBType
  enabled: boolean
  cron: string
  folder_tpl: string
  retention: number
  missing: boolean
}

export interface TargetUpdate {
  enabled: boolean
  cron: string
  folder_tpl: string
  retention: number
}

export type TargetUpdated = Target & { warning?: string }

export interface Job {
  id: number
  agent_id: number
  agent_name?: string
  target_id: number | null
  kind: JobKind
  connection: string
  database: string
  s3_key: string
  meta?: Record<string, string>
  status: JobStatus
  trigger: 'schedule' | 'manual' | string
  created_at: string
  started_at: string | null
  finished_at: string | null
  size_bytes: number
  sha256: string
  error: string
  deleted_at: string | null
  log?: string
}

export interface JobFilter {
  agent_id?: number
  target_id?: number
  status?: string
  kind?: string
  from?: string
  to?: string
  limit?: number
  offset?: number
}

export interface RestoreRequest {
  agent_id: number
  connection: string
  database: string
  confirm: string
}

export interface Upcoming {
  target_id: number
  at: string
  agent_name: string
  connection: string
  database: string
}

export interface Dashboard {
  agents_online: number
  agents_offline: number
  recent_jobs: Job[]
  failures_24h: number
  upcoming: Upcoming[]
}

export interface Me {
  user: string
  tz: string
}
