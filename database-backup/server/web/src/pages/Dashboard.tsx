import { useQuery } from '@tanstack/react-query'
import { api } from '../api'
import JobsTable from '../components/JobsTable'
import { formatDate } from '../lib'

function Card({ title, value, cls }: { title: string; value: number; cls: string }) {
  return (
    <div className="card p-4">
      <div className="text-xs font-medium uppercase tracking-wide text-slate-500">{title}</div>
      <div className={`mt-1 text-3xl font-semibold ${cls}`}>{value}</div>
    </div>
  )
}

export default function Dashboard() {
  const q = useQuery({ queryKey: ['dashboard'], queryFn: api.dashboard, refetchInterval: 15000 })
  if (q.isLoading) return <p className="text-slate-500">Carregando…</p>
  if (q.isError || !q.data) return <p className="text-red-600">{q.error?.message}</p>
  const d = q.data
  return (
    <div className="space-y-6">
      <h1 className="text-xl font-semibold">Dashboard</h1>
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-3">
        <Card title="Servidores online" value={d.agents_online} cls="text-green-600" />
        <Card title="Servidores offline" value={d.agents_offline} cls={d.agents_offline ? 'text-red-600' : 'text-slate-400'} />
        <Card title="Falhas nas últimas 24h" value={d.failures_24h} cls={d.failures_24h ? 'text-red-600' : 'text-slate-400'} />
      </div>
      <section>
        <h2 className="mb-2 text-sm font-semibold text-slate-600">Últimos jobs</h2>
        <JobsTable jobs={d.recent_jobs} />
      </section>
      <section>
        <h2 className="mb-2 text-sm font-semibold text-slate-600">Próximos agendados</h2>
        <div className="card overflow-x-auto">
          <table className="min-w-full divide-y divide-slate-200">
            <thead><tr>{['Quando', 'Servidor', 'Conexão', 'Banco'].map((h) => <th key={h} className="th">{h}</th>)}</tr></thead>
            <tbody className="divide-y divide-slate-100">
              {d.upcoming.map((u) => (
                <tr key={`${u.target_id}-${u.at}`}>
                  <td className="td">{formatDate(u.at)}</td><td className="td">{u.agent_name}</td>
                  <td className="td">{u.connection}</td><td className="td font-medium">{u.database}</td>
                </tr>
              ))}
              {d.upcoming.length === 0 && <tr><td colSpan={4} className="td text-center text-slate-400">Nenhum backup agendado.</td></tr>}
            </tbody>
          </table>
        </div>
      </section>
    </div>
  )
}
