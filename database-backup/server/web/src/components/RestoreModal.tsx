import { useEffect, useState } from 'react'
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

  // Defaults apply only while nothing was selected; a selection that vanished resolves to undefined.
  const agentOpt = agentSel === null ? options[0] : options.find((o) => o.agent.id === agentSel)
  const agentId = agentOpt?.agent.id ?? 0
  const conn = connSel === null ? agentOpt?.conns[0] : agentOpt?.conns.find((c) => c.name === connSel)
  const connName = conn?.name ?? ''
  const dbSel: string | null = !conn
    ? null
    : dbSelRaw === null
      ? conn.databases.includes(job.database) ? job.database : NEW
      : dbSelRaw === NEW || conn.databases.includes(dbSelRaw) ? dbSelRaw : null
  const resolved = !!agentOpt && !!conn && dbSel !== null
  const database = dbSel === NEW ? newName : dbSel ?? ''

  // The confirmation is bound to the full effective target.
  const targetKey = resolved && database !== '' ? JSON.stringify([agentId, connName, database]) : ''
  const [confirmFor, setConfirmFor] = useState('')
  const typed = confirmFor === targetKey ? confirm : ''
  useEffect(() => {
    if (confirmFor !== targetKey) { setConfirm(''); setConfirmFor('') }
  }, [confirmFor, targetKey])
  const ok = resolved && database !== '' && typed === database && !busy

  const pickAgent = (id: number) => { setAgentSel(id); setConnSel(null); setDbSel(null) }
  const pickConn = (name: string) => { setConnSel(name); setDbSel(null) }

  const submit = async () => {
    setBusy(true)
    setError('')
    try {
      onDone(await api.restore(job.id, { agent_id: agentId, connection: connName, database, confirm: typed }))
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
            <select id="rs-agent" className="input" value={agentOpt ? agentId : ''} onChange={(e) => pickAgent(Number(e.target.value))}>
              {!agentOpt && <option value="">Selecione…</option>}
              {options.map((o) => <option key={o.agent.id} value={o.agent.id}>{o.agent.name}</option>)}
            </select>
          </div>
          <div>
            <label className="label" htmlFor="rs-conn">Conexão</label>
            <select id="rs-conn" className="input" value={conn ? connName : ''} onChange={(e) => pickConn(e.target.value)}>
              {!conn && <option value="">Selecione…</option>}
              {agentOpt?.conns.map((c) => <option key={c.name} value={c.name}>{c.name} ({c.type} {c.server_version})</option>)}
            </select>
          </div>
          <div>
            <label className="label" htmlFor="rs-db">Banco de destino</label>
            <select id="rs-db" className="input" value={dbSel ?? ''} onChange={(e) => setDbSel(e.target.value)}>
              {dbSel === null && <option value="">Selecione…</option>}
              {conn?.databases.map((d) => <option key={d} value={d}>{d}</option>)}
              <option value={NEW}>Novo nome…</option>
            </select>
            {dbSel === NEW && (
              <input aria-label="Novo nome do banco" className="input mt-1" value={newName} onChange={(e) => setNewName(e.target.value)} />
            )}
          </div>
          {!resolved && <p role="alert" className="text-sm text-amber-700">A seleção anterior não está mais disponível; escolha o destino novamente.</p>}
          <p className="rounded-md bg-red-50 p-3 text-sm text-red-800">
            O banco <strong>{database}</strong> será apagado e recriado. Pare a aplicação que usa este banco antes de restaurar, para que ela não reconecte durante o processo.
          </p>
          <div>
            <label className="label" htmlFor="rs-confirm">Digite o nome do banco para confirmar</label>
            <input id="rs-confirm" className="input" autoComplete="off" value={typed} onChange={(e) => { setConfirm(e.target.value); setConfirmFor(targetKey) }} />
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
