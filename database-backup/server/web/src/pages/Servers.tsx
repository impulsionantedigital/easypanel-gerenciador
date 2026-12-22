import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api } from '../api'
import { Modal, errMsg, useToast } from '../components/ui'
import { formatDate } from '../lib'
import type { Agent, CreatedAgent } from '../types'

function AddModal({ onClose }: { onClose: () => void }) {
  const qc = useQueryClient()
  const [name, setName] = useState('')
  const [error, setError] = useState('')
  const [created, setCreated] = useState<CreatedAgent | null>(null)
  const [copied, setCopied] = useState(false)
  const create = useMutation({
    mutationFn: () => api.createAgent(name.trim()),
    onSuccess: (r) => { setCreated(r); qc.invalidateQueries({ queryKey: ['agents'] }) },
    onError: (e) => setError(errMsg(e)),
  })
  const copy = async () => {
    try { await navigator.clipboard.writeText(created!.env); setCopied(true) } catch { setError('Não foi possível copiar; selecione o texto manualmente.') }
  }
  return (
    <Modal title="Adicionar servidor" onClose={onClose} wide>
      {!created ? (
        <form className="space-y-3" onSubmit={(e) => { e.preventDefault(); setError(''); create.mutate() }}>
          <div>
            <label className="label" htmlFor="ag-name">Nome do servidor</label>
            <input id="ag-name" className="input" autoFocus value={name} onChange={(e) => setName(e.target.value)} placeholder="ex.: producao-1" />
            <p className="mt-1 text-xs text-slate-500">Letras, números, ponto, hífen e sublinhado (até 64 caracteres).</p>
          </div>
          {error && <p role="alert" className="text-sm text-red-600">{error}</p>}
          <div className="flex justify-end gap-2">
            <button type="button" className="btn" onClick={onClose}>Cancelar</button>
            <button className="btn btn-primary" disabled={!name.trim() || create.isPending}>Criar</button>
          </div>
        </form>
      ) : (
        <div className="space-y-3">
          <p className="rounded-md bg-amber-50 p-3 text-sm text-amber-800">Copie agora: o token não será exibido novamente.</p>
          <pre className="max-h-80 overflow-auto rounded-md bg-slate-900 p-3 text-xs text-slate-100">{created.env}</pre>
          {error && <p role="alert" className="text-sm text-red-600">{error}</p>}
          <div className="flex justify-end gap-2">
            <button className="btn" onClick={copy}>{copied ? 'Copiado!' : 'Copiar'}</button>
            <button className="btn btn-primary" onClick={onClose}>Concluir</button>
          </div>
        </div>
      )}
    </Modal>
  )
}

export default function Servers() {
  const qc = useQueryClient()
  const toast = useToast()
  const [adding, setAdding] = useState(false)
  const [revoking, setRevoking] = useState<Agent | null>(null)
  const q = useQuery({ queryKey: ['agents'], queryFn: api.agents, refetchInterval: 15000 })
  const revoke = useMutation({
    mutationFn: (id: number) => api.revokeAgent(id),
    onSuccess: () => { toast('Servidor revogado'); setRevoking(null); qc.invalidateQueries({ queryKey: ['agents'] }) },
    onError: (e) => { toast(errMsg(e), 'err'); setRevoking(null) },
  })
  return (
    <div className="space-y-4">
      <div className="flex items-center justify-between">
        <h1 className="text-xl font-semibold">Servidores</h1>
        <button className="btn btn-primary" onClick={() => setAdding(true)}>Adicionar servidor</button>
      </div>
      {q.isError && <p className="text-red-600">{q.error.message}</p>}
      <div className="card overflow-x-auto">
        <table className="min-w-full divide-y divide-slate-200">
          <thead><tr>{['Nome', 'Online', 'Versão', 'Visto por último', 'Conexões', ''].map((h) => <th key={h} className="th">{h}</th>)}</tr></thead>
          <tbody className="divide-y divide-slate-100">
            {q.data?.map((a) => (
              <tr key={a.id} className={a.revoked ? 'opacity-60' : ''}>
                <td className="td font-medium">{a.name}</td>
                <td className="td">
                  {a.revoked ? <span className="rounded-full bg-slate-200 px-2 py-0.5 text-xs text-slate-600">Revogado</span>
                    : a.online ? <span className="rounded-full bg-green-100 px-2 py-0.5 text-xs text-green-800">Online</span>
                    : <span className="rounded-full bg-red-100 px-2 py-0.5 text-xs text-red-800">Offline</span>}
                </td>
                <td className="td">{a.version || '—'}</td>
                <td className="td">{formatDate(a.last_seen)}</td>
                <td className="td">{a.connections.length}</td>
                <td className="td text-right">{!a.revoked && <button className="btn" onClick={() => setRevoking(a)}>Revogar</button>}</td>
              </tr>
            ))}
            {q.data?.length === 0 && <tr><td colSpan={6} className="td text-center text-slate-400">Nenhum servidor cadastrado.</td></tr>}
          </tbody>
        </table>
      </div>
      {adding && <AddModal onClose={() => setAdding(false)} />}
      {revoking && (
        <Modal title="Revogar servidor" onClose={() => setRevoking(null)}>
          <p className="text-sm">Revogar <strong>{revoking.name}</strong>? O agente deixará de se conectar e seus jobs pendentes serão cancelados. Esta ação não pode ser desfeita.</p>
          <div className="mt-5 flex justify-end gap-2">
            <button className="btn" onClick={() => setRevoking(null)}>Cancelar</button>
            <button className="btn btn-danger" disabled={revoke.isPending} onClick={() => revoke.mutate(revoking.id)}>Revogar</button>
          </div>
        </Modal>
      )}
    </div>
  )
}
