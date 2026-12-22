import { useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { api, downloadUrl } from '../api'
import JobsTable from '../components/JobsTable'
import RestoreModal from '../components/RestoreModal'
import { Drawer, StatusBadge, useToast } from '../components/ui'
import { formatDate } from '../lib'
import type { Job } from '../types'

const PAGE = 25

function LogDrawer({ id, onClose }: { id: number; onClose: () => void }) {
  const q = useQuery({
    queryKey: ['job', id],
    queryFn: () => api.job(id),
    refetchInterval: (query) => {
      const s = query.state.data?.status
      return s === 'running' || s === 'pending' ? 3000 : false
    },
  })
  const j = q.data
  return (
    <Drawer title={`Job #${id}`} onClose={onClose}>
      {q.isError && <p className="text-red-600">{q.error.message}</p>}
      {j && (
        <div className="space-y-3 text-sm">
          <div className="flex items-center gap-3"><StatusBadge status={j.status} /><span>{formatDate(j.created_at)}</span></div>
          <div className="break-all font-mono text-xs text-slate-500">{j.s3_key}</div>
          {j.error && <p className="rounded-md bg-red-50 p-3 text-red-800">{j.error}</p>}
          <pre className="max-h-[70vh] overflow-auto whitespace-pre-wrap rounded-md bg-slate-900 p-3 text-xs text-slate-100">{j.log || '(sem log)'}</pre>
        </div>
      )}
    </Drawer>
  )
}

export default function History() {
  const qc = useQueryClient()
  const toast = useToast()
  const [f, setF] = useState({ agent_id: '', target_id: '', status: '', kind: '', from: '', to: '' })
  const [page, setPage] = useState(0)
  const [logId, setLogId] = useState<number | null>(null)
  const [restoring, setRestoring] = useState<Job | null>(null)

  const agents = useQuery({ queryKey: ['agents'], queryFn: api.agents })
  const targets = useQuery({ queryKey: ['targets'], queryFn: api.targets })
  const filter = {
    agent_id: f.agent_id ? Number(f.agent_id) : undefined,
    target_id: f.target_id ? Number(f.target_id) : undefined,
    status: f.status, kind: f.kind,
    from: f.from ? new Date(f.from + 'T00:00:00').toISOString() : undefined,
    to: f.to ? new Date(f.to + 'T23:59:59').toISOString() : undefined,
    limit: PAGE + 1, offset: page * PAGE,
  }
  const jobs = useQuery({ queryKey: ['jobs', filter], queryFn: () => api.jobs(filter), refetchInterval: 10000 })
  const rows = (jobs.data ?? []).slice(0, PAGE)
  const hasNext = (jobs.data?.length ?? 0) > PAGE

  const set = (k: keyof typeof f) => (e: { target: { value: string } }) => { setF({ ...f, [k]: e.target.value }); setPage(0) }
  const ready = !!agents.data && !!targets.data
  const restorable = (j: Job) => j.kind === 'backup' && j.status === 'success' && !j.deleted_at && !!j.sha256

  return (
    <div className="space-y-4">
      <h1 className="text-xl font-semibold">Histórico</h1>
      <div className="card grid grid-cols-2 gap-3 p-4 lg:grid-cols-6">
        <div>
          <label className="label" htmlFor="h-srv">Servidor</label>
          <select id="h-srv" className="input" value={f.agent_id} onChange={set('agent_id')}>
            <option value="">Todos</option>
            {agents.data?.map((a) => <option key={a.id} value={a.id}>{a.name}</option>)}
          </select>
        </div>
        <div>
          <label className="label" htmlFor="h-db">Banco</label>
          <select id="h-db" className="input" value={f.target_id} onChange={set('target_id')}>
            <option value="">Todos</option>
            {targets.data?.filter((t) => !f.agent_id || t.agent_id === Number(f.agent_id)).map((t) => (
              <option key={t.id} value={t.id}>{t.agent_name} / {t.connection} / {t.database}</option>
            ))}
          </select>
          <p className="mt-1 text-xs text-slate-400">Restaurações não entram neste filtro.</p>
        </div>
        <div>
          <label className="label" htmlFor="h-st">Status</label>
          <select id="h-st" className="input" value={f.status} onChange={set('status')}>
            <option value="">Todos</option>
            <option value="success">Sucesso</option><option value="failed">Falhou</option>
            <option value="running">Em execução</option><option value="pending">Pendente</option><option value="expired">Expirado</option>
          </select>
        </div>
        <div>
          <label className="label" htmlFor="h-kind">Tipo</label>
          <select id="h-kind" className="input" value={f.kind} onChange={set('kind')}>
            <option value="">Todos</option><option value="backup">Backup</option><option value="restore">Restauração</option>
          </select>
        </div>
        <div>
          <label className="label" htmlFor="h-from">De</label>
          <input id="h-from" type="date" className="input" value={f.from} onChange={set('from')} />
        </div>
        <div>
          <label className="label" htmlFor="h-to">Até</label>
          <input id="h-to" type="date" className="input" value={f.to} onChange={set('to')} />
        </div>
      </div>
      {jobs.isError && <p className="text-red-600">{jobs.error.message}</p>}
      <JobsTable jobs={rows} actions={(j) => (
        <span className="space-x-1">
          <button className="btn" onClick={() => setLogId(j.id)}>Log</button>
          {restorable(j) && <a className="btn" href={downloadUrl(j.id)}>Baixar</a>}
          {restorable(j) && <button className="btn" disabled={!ready} onClick={() => setRestoring(j)}>Restaurar</button>}
        </span>
      )} />
      <div className="flex items-center justify-between text-sm">
        <button className="btn" disabled={page === 0} onClick={() => setPage(page - 1)}>Anterior</button>
        <span className="text-slate-500">Página {page + 1}</span>
        <button className="btn" disabled={!hasNext} onClick={() => setPage(page + 1)}>Próxima</button>
      </div>
      {logId !== null && <LogDrawer id={logId} onClose={() => setLogId(null)} />}
      {restoring && (() => {
        const t = targets.data?.find((x) => x.id === restoring.target_id)
        const type = t?.db_type
        return type ? (
          <RestoreModal job={restoring} dbType={type} agents={agents.data ?? []} onClose={() => setRestoring(null)}
            onDone={(j) => { toast(`Restauração enfileirada (job #${j.id})`); setRestoring(null); qc.invalidateQueries({ queryKey: ['jobs'] }) }} />
        ) : null
      })()}
    </div>
  )
}
