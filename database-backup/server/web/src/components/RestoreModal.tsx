import { useState } from 'react'
import { api } from '../api'
import type { Agent, DBType, Job } from '../types'
import { Modal, errMsg } from './ui'

const NEW = '__new__'

interface Props {
  job: Job
  dbType: DBType
  agents: Agent[]
  onClose: () => void
  onDone: (j: Job) => void
}

export default function RestoreModal({ job, dbType, agents, onClose, onDone }: Props) {
  // Only non-revoked agents' connections of the same db_type, without error.
  const options = agents
    .filter((a) => !a.revoked)
    .map((a) => ({ agent: a, conns: a.connections.filter((c) => c.type === dbType && !c.error) }))
    .filter((o) => o.conns.length > 0)

  // Selections are overrides; effective values are derived so late-arriving agents work.
  const [agentSel, setAgentSel] = useState<number | null>(null)
  const [connSel, setConnSel] = useState<string | null>(null)
  const [dbSelRaw, setDbSel] = useState<string | null>(null)
  const [newName, setNewName] = useState(job.database)
  const [confirm, setConfirm] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  const agentOpt = options.find((o) => o.agent.id === agentSel) ?? options[0]
  const agentId = agentOpt?.agent.id ?? 0
  const conn = agentOpt?.conns.find((c) => c.name === connSel) ?? agentOpt?.conns[0]
  const connName = conn?.name ?? ''
  const dbSel = dbSelRaw !== null && (dbSelRaw === NEW || conn?.databases.includes(dbSelRaw))
    ? dbSelRaw
    : conn?.databases.includes(job.database) ? job.database : NEW

  const database = dbSel === NEW ? newName : dbSel
  const ok = !!conn && database !== '' && confirm === database && !busy

  const pickAgent = (id: number) => { setAgentSel(id); setConnSel(null); setDbSel(null); setConfirm('') }
  const pickConn = (name: string) => { setConnSel(name); setDbSel(null); setConfirm('') }

  const submit = async () => {
    setBusy(true)
    setError('')
    try {
      onDone(await api.restore(job.id, { agent_id: agentId, connection: connName, database, confirm }))
    } catch (e) {
      setError(errMsg(e))
      setBusy(false)
    }
  }

  return (
    <Modal title={`Restaurar backup #${job.id}`} onClose={onClose}>
      {options.length === 0 ? (
        <p className="text-sm text-slate-600">Nenhuma conexão disponível do tipo {dbType} (sem erro) em servidores ativos.</p>
      ) : (
        <div className="space-y-3">
          <div>
            <label className="label" htmlFor="rs-agent">Servidor</label>
            <select id="rs-agent" className="input" value={agentId} onChange={(e) => pickAgent(Number(e.target.value))}>
              {options.map((o) => <option key={o.agent.id} value={o.agent.id}>{o.agent.name}</option>)}
            </select>
          </div>
          <div>
            <label className="label" htmlFor="rs-conn">Conexão</label>
            <select id="rs-conn" className="input" value={connName} onChange={(e) => pickConn(e.target.value)}>
              {agentOpt?.conns.map((c) => <option key={c.name} value={c.name}>{c.name} ({c.type} {c.server_version})</option>)}
            </select>
          </div>
          <div>
            <label className="label" htmlFor="rs-db">Banco de destino</label>
            <select id="rs-db" className="input" value={dbSel} onChange={(e) => { setDbSel(e.target.value); setConfirm('') }}>
              {conn?.databases.map((d) => <option key={d} value={d}>{d}</option>)}
              <option value={NEW}>Novo nome…</option>
            </select>
            {dbSel === NEW && (
              <input aria-label="Novo nome do banco" className="input mt-1" value={newName} onChange={(e) => { setNewName(e.target.value); setConfirm('') }} />
            )}
          </div>
          <p className="rounded-md bg-red-50 p-3 text-sm text-red-800">
            O banco <strong>{database}</strong> será apagado e recriado.
          </p>
          <div>
            <label className="label" htmlFor="rs-confirm">Digite o nome do banco para confirmar</label>
            <input id="rs-confirm" className="input" autoComplete="off" value={confirm} onChange={(e) => setConfirm(e.target.value)} />
          </div>
          {error && <p role="alert" className="text-sm text-red-600">{error}</p>}
        </div>
      )}
      <div className="mt-5 flex justify-end gap-2">
        <button className="btn" onClick={onClose}>Cancelar</button>
        <button className="btn btn-danger" disabled={!ok} onClick={submit}>Restaurar</button>
      </div>
    </Modal>
  )
}
