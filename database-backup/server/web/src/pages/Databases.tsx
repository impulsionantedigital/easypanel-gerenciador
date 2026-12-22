import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../api'
import CronField from '../components/CronField'
import { errMsg, useToast } from '../components/ui'
import { keyPreview } from '../lib'
import type { Agent, Target } from '../types'

function TargetRow({ t, tz }: { t: Target; tz?: string }) {
  const qc = useQueryClient()
  const toast = useToast()
  const [enabled, setEnabled] = useState(t.enabled)
  const [cron, setCron] = useState(t.cron)
  const [cronOk, setCronOk] = useState(true)
  const [folder, setFolder] = useState(t.folder_tpl)
  const [retention, setRetention] = useState(t.retention)
  const retOk = Number.isInteger(retention) && retention >= 1 && retention <= 1000
  const dirty = enabled !== t.enabled || cron !== t.cron || folder !== t.folder_tpl || retention !== t.retention

  const save = useMutation({
    mutationFn: () => api.updateTarget(t.id, { enabled, cron, folder_tpl: folder, retention }),
    onSuccess: (r) => {
      toast(r.warning ?? 'Configuração salva', r.warning ? 'warn' : 'ok')
      qc.invalidateQueries({ queryKey: ['targets'] })
    },
    onError: (e) => toast(errMsg(e), 'err'),
  })
  const run = useMutation({
    mutationFn: () => api.runTarget(t.id),
    onSuccess: (j) => { toast(`Backup enfileirado (job #${j.id})`); qc.invalidateQueries({ queryKey: ['jobs'] }) },
    onError: (e) => toast(errMsg(e), 'err'),
  })

  return (
    <div className="grid grid-cols-1 gap-3 border-t border-slate-100 px-4 py-3 lg:grid-cols-12">
      <div className="lg:col-span-2">
        <div className="font-medium">{t.database}</div>
        {t.missing && <span className="rounded-full bg-amber-100 px-2 py-0.5 text-xs text-amber-800">não encontrado</span>}
        <label className="mt-2 flex items-center gap-2 text-sm">
          <input type="checkbox" role="switch" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} />
          Ativo
        </label>
      </div>
      <div className="lg:col-span-3">
        <span className="label">Agendamento</span>
        <CronField value={cron} onChange={setCron} onValidity={setCronOk} tz={tz} />
      </div>
      <div className="lg:col-span-4">
        <label className="label" htmlFor={`f${t.id}`}>Pasta de destino</label>
        <input id={`f${t.id}`} className="input font-mono" placeholder="{servidor}/{conexao}" value={folder} onChange={(e) => setFolder(e.target.value)} />
        <p className="mt-1 break-all font-mono text-xs text-slate-500">{keyPreview(folder, t.agent_name, t.connection, t.database)}</p>
      </div>
      <div className="lg:col-span-1">
        <label className="label" htmlFor={`r${t.id}`}>Retenção</label>
        <input id={`r${t.id}`} type="number" min={1} max={1000} className="input" value={retention} onChange={(e) => setRetention(Number(e.target.value))} aria-invalid={!retOk} />
        {!retOk && <p role="alert" className="mt-1 text-xs text-red-600">Entre 1 e 1000</p>}
      </div>
      <div className="flex flex-col gap-1 lg:col-span-2">
        <button className="btn btn-primary" disabled={!dirty || !cronOk || !retOk || save.isPending} onClick={() => save.mutate()}>Salvar</button>
        <button className="btn" disabled={run.isPending || t.missing} onClick={() => run.mutate()}>Backup agora</button>
      </div>
    </div>
  )
}

function ServerTree({ agent, targets, tz }: { agent: Agent; targets: Target[]; tz?: string }) {
  const names = new Set([...agent.connections.map((c) => c.name), ...targets.map((t) => t.connection)])
  return (
    <section className="card overflow-hidden">
      <h2 className="bg-slate-100 px-4 py-2 text-sm font-semibold">{agent.name}</h2>
      {[...names].map((name) => {
        const conn = agent.connections.find((c) => c.name === name)
        const ts = targets.filter((t) => t.connection === name)
        return (
          <div key={name}>
            <div className="flex flex-wrap items-baseline gap-2 px-4 py-2 text-sm">
              <span className="font-medium">{name}</span>
              {conn && <span className="text-slate-500">{conn.type} {conn.server_version}</span>}
              {conn?.error && <span className="text-red-600">Erro de conexão: {conn.error}</span>}
              {!conn && <span className="text-amber-700">conexão não encontrada</span>}
            </div>
            {ts.map((t) => <TargetRow key={t.id} t={t} tz={tz} />)}
          </div>
        )
      })}
    </section>
  )
}

export default function Databases() {
  const agents = useQuery({ queryKey: ['agents'], queryFn: api.agents })
  const targets = useQuery({ queryKey: ['targets'], queryFn: api.targets })
  const me = useQuery({ queryKey: ['me'], queryFn: api.me })
  if (agents.isLoading || targets.isLoading) return <p className="text-slate-500">Carregando…</p>
  const err = agents.error ?? targets.error
  if (err) return <p className="text-red-600">{err.message}</p>
  const list = (agents.data ?? []).filter((a) => !a.revoked)
  return (
    <div className="space-y-4">
      <h1 className="text-xl font-semibold">Bancos</h1>
      {list.map((a) => <ServerTree key={a.id} agent={a} targets={(targets.data ?? []).filter((t) => t.agent_id === a.id)} tz={me.data?.tz} />)}
      {list.length === 0 && <p className="text-slate-400">Nenhum servidor ativo.</p>}
    </div>
  )
}
