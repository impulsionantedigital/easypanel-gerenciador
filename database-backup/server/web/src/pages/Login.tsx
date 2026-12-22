import { useState, type FormEvent } from 'react'
import { useNavigate } from 'react-router-dom'
import { useQueryClient } from '@tanstack/react-query'
import { api } from '../api'
import { errMsg } from '../components/ui'

export default function Login() {
  const [user, setUser] = useState('')
  const [password, setPassword] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const nav = useNavigate()
  const qc = useQueryClient()

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      await api.login(user, password)
      qc.clear()
      nav('/', { replace: true })
    } catch (err) {
      setError(errMsg(err))
      setBusy(false)
    }
  }
  return (
    <div className="flex min-h-screen items-center justify-center p-4">
      <form onSubmit={submit} className="card w-full max-w-sm space-y-4 p-6">
        <h1 className="text-lg font-semibold">Backup de Bancos</h1>
        <div>
          <label className="label" htmlFor="user">Usuário</label>
          <input id="user" className="input" autoFocus autoComplete="username" value={user} onChange={(e) => setUser(e.target.value)} />
        </div>
        <div>
          <label className="label" htmlFor="pw">Senha</label>
          <input id="pw" type="password" className="input" autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)} />
        </div>
        {error && <p role="alert" className="text-sm text-red-600">{error}</p>}
        <button className="btn btn-primary w-full" disabled={busy || !user || !password}>Entrar</button>
      </form>
    </div>
  )
}
