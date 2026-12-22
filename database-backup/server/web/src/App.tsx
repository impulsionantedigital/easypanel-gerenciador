import { useEffect } from 'react'
import { Navigate, NavLink, Outlet, Route, Routes, useNavigate } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { api, setUnauthorizedHandler } from './api'
import Login from './pages/Login'
import Dashboard from './pages/Dashboard'
import Servers from './pages/Servers'
import Databases from './pages/Databases'
import History from './pages/History'

function Layout() {
  const nav = useNavigate()
  const qc = useQueryClient()
  const me = useQuery({ queryKey: ['me'], queryFn: api.me })

  useEffect(() => {
    setUnauthorizedHandler(() => {
      qc.clear()
      nav('/login', { replace: true })
    })
  }, [nav, qc])

  if (me.isLoading) return <p className="p-8 text-slate-500">Carregando…</p>
  if (me.isError) return <Navigate to="/login" replace />

  const link = ({ isActive }: { isActive: boolean }) =>
    `block rounded-md px-3 py-2 text-sm font-medium ${isActive ? 'bg-indigo-600 text-white' : 'text-slate-300 hover:bg-slate-800'}`
  const logout = async () => {
    try { await api.logout() } finally { qc.clear(); nav('/login', { replace: true }) }
  }
  return (
    <div className="flex min-h-screen">
      <aside className="flex w-56 shrink-0 flex-col bg-slate-900 p-4">
        <div className="mb-6 px-3 text-sm font-semibold text-white">Backup de Bancos</div>
        <nav className="flex-1 space-y-1">
          <NavLink to="/" end className={link}>Dashboard</NavLink>
          <NavLink to="/servidores" className={link}>Servidores</NavLink>
          <NavLink to="/bancos" className={link}>Bancos</NavLink>
          <NavLink to="/historico" className={link}>Histórico</NavLink>
        </nav>
        <div className="px-3 text-xs text-slate-400">{me.data?.user}</div>
        <button onClick={logout} className="mt-1 rounded-md px-3 py-2 text-left text-sm text-slate-300 hover:bg-slate-800">Sair</button>
      </aside>
      <main className="min-w-0 flex-1 p-6"><Outlet /></main>
    </div>
  )
}

export default function App() {
  return (
    <Routes>
      <Route path="/login" element={<Login />} />
      <Route element={<Layout />}>
        <Route path="/" element={<Dashboard />} />
        <Route path="/servidores" element={<Servers />} />
        <Route path="/bancos" element={<Databases />} />
        <Route path="/historico" element={<History />} />
        <Route path="*" element={<Navigate to="/" replace />} />
      </Route>
    </Routes>
  )
}
