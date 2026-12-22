import type { Job } from '../types'
import { formatDate, formatDuration, formatSize } from '../lib'
import { StatusBadge } from './ui'

export const kindLabel = (j: Job) => (j.kind === 'restore' ? 'Restauração' : j.trigger === 'manual' ? 'Backup (manual)' : 'Backup (agendado)')

export default function JobsTable({ jobs, actions }: { jobs: Job[]; actions?: (j: Job) => React.ReactNode }) {
  return (
    <div className="card overflow-x-auto">
      <table className="min-w-full divide-y divide-slate-200">
        <thead>
          <tr>
            {['Data', 'Servidor', 'Banco', 'Tipo', 'Status', 'Tamanho', 'Duração'].map((h) => <th key={h} className="th">{h}</th>)}
            {actions && <th className="th" />}
          </tr>
        </thead>
        <tbody className="divide-y divide-slate-100">
          {jobs.map((j) => (
            <tr key={j.id}>
              <td className="td whitespace-nowrap">{formatDate(j.created_at)}</td>
              <td className="td">{j.agent_name ?? j.agent_id}</td>
              <td className="td"><span className="font-medium">{j.database}</span> <span className="text-xs text-slate-400">{j.connection}</span></td>
              <td className="td">{kindLabel(j)}</td>
              <td className="td"><StatusBadge status={j.status} /></td>
              <td className="td">{formatSize(j.size_bytes)}</td>
              <td className="td">{formatDuration(j.started_at, j.finished_at)}</td>
              {actions && <td className="td whitespace-nowrap text-right">{actions(j)}</td>}
            </tr>
          ))}
          {jobs.length === 0 && <tr><td colSpan={8} className="td text-center text-slate-400">Nenhum job encontrado.</td></tr>}
        </tbody>
      </table>
    </div>
  )
}
