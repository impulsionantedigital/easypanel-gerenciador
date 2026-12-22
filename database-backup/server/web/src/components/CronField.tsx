import { useState } from 'react'
import { cronError, formatDate, nextRuns } from '../lib'

export const CRON_PRESETS = [
  { label: 'Diário 02:00', cron: '0 2 * * *' },
  { label: 'A cada 6h', cron: '0 */6 * * *' },
  { label: 'Semanal dom 03:00', cron: '0 3 * * 0' },
]
const CUSTOM = 'custom'

interface Props {
  value: string
  onChange: (cron: string) => void
  onValidity?: (ok: boolean) => void
  showPreview?: boolean
}

export default function CronField({ value, onChange, onValidity, showPreview = true }: Props) {
  const initial = CRON_PRESETS.find((p) => p.cron === value)
  const [mode, setMode] = useState<string>(initial ? initial.cron : CUSTOM)
  const [text, setText] = useState(value)
  const [error, setError] = useState<string | null>(null)

  const choose = (v: string) => {
    setMode(v)
    if (v === CUSTOM) return
    setText(v)
    setError(null)
    onValidity?.(true)
    onChange(v)
  }

  const type = (v: string) => {
    setText(v)
    const err = v.trim() === '' ? null : cronError(v)
    setError(err)
    onValidity?.(!err)
    if (!err) onChange(v.trim())
  }

  const current = mode === CUSTOM ? (error ? '' : text.trim()) : mode
  const runs = showPreview && current ? nextRuns(current, 3) : []

  return (
    <div>
      <select aria-label="Agendamento" className="input" value={mode} onChange={(e) => choose(e.target.value)}>
        {CRON_PRESETS.map((p) => (
          <option key={p.cron} value={p.cron}>{p.label}</option>
        ))}
        <option value={CUSTOM}>Personalizado</option>
      </select>
      {mode === CUSTOM && (
        <input aria-label="Expressão cron" className="input mt-1 font-mono" placeholder="0 2 * * *" value={text} onChange={(e) => type(e.target.value)} />
      )}
      {error && <p role="alert" className="mt-1 text-xs text-red-600">{error}</p>}
      {runs.length > 0 && (
        <p className="mt-1 text-xs text-slate-500">
          Próximas: {runs.map((d) => formatDate(d)).join(' · ')}
        </p>
      )}
    </div>
  )
}
