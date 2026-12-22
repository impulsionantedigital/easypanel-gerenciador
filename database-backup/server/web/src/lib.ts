import parser from 'cron-parser'

const pad = (n: number) => String(n).padStart(2, '0')

export function stamp(d: Date): string {
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}_${pad(d.getHours())}-${pad(d.getMinutes())}-${pad(d.getSeconds())}`
}

// Mirrors s3store.BuildBackupKeyWithSuffix (internal/s3store/keys.go).
const sanitize = (v: string) => {
  const r = v.replace(/[/\\]/g, '_')
  return r === '' || r === '.' || r === '..' ? '_' : r
}

/** The random suffix is shown as xxxxxx. */
export function keyPreview(tpl: string, server: string, connection: string, database: string, at: Date = new Date()): string {
  let t = tpl
  if (t.replace(/^[/ ]+|[/ ]+$/g, '') === '') t = '{servidor}/{conexao}'
  const folder = t.replace(/\{(servidor|conexao|banco)\}/g, (m) =>
    sanitize(m === '{servidor}' ? server : m === '{conexao}' ? connection : database),
  )
  const parts = folder.split('/').filter((p) => p !== '').map(sanitize)
  parts.push(sanitize(database), `${stamp(at)}-xxxxxx.sql.gz`)
  if (parts[0] === '_central') parts[0] = '__central'
  return parts.join('/')
}

export function cronError(expr: string): string | null {
  if (expr.trim() === '') return 'Informe uma expressão cron'
  if (expr.trim().split(/\s+/).length !== 5) return 'Use 5 campos: minuto hora dia mês dia-da-semana'
  try {
    parser.parseExpression(expr)
    return null
  } catch (e) {
    return 'Expressão cron inválida' + (e instanceof Error && e.message ? ` (${e.message})` : '')
  }
}

export function nextRuns(expr: string, n = 3, from: Date = new Date(), tz?: string): Date[] {
  if (cronError(expr)) return []
  const it = parser.parseExpression(expr, { currentDate: from, tz })
  return Array.from({ length: n }, () => it.next().toDate())
}

export interface Preview { runs: string[]; label: string }

/** Tz-aware preview; falls back to "(fuso indisponível)" without tz when the zone is rejected. */
export function previewRuns(expr: string, tz: string, n = 3): Preview {
  try {
    const runs = nextRuns(expr, n, new Date(), tz).map((d) => formatDate(d, tz))
    return { runs, label: `(fuso do servidor: ${tz})` }
  } catch {
    try {
      return { runs: nextRuns(expr, n).map((d) => formatDate(d)), label: '(fuso indisponível)' }
    } catch {
      return { runs: [], label: '(fuso indisponível)' }
    }
  }
}

export function formatDate(iso: string | Date | null | undefined, timeZone?: string): string {
  if (!iso) return '—'
  const d = typeof iso === 'string' ? new Date(iso) : iso
  return new Intl.DateTimeFormat('pt-BR', { dateStyle: 'short', timeStyle: 'medium', timeZone }).format(d)
}

export function formatSize(bytes: number): string {
  if (!bytes) return '—'
  const u = ['B', 'KB', 'MB', 'GB', 'TB']
  let v = bytes
  let i = 0
  while (v >= 1024 && i < u.length - 1) {
    v /= 1024
    i++
  }
  return `${i === 0 ? v : v.toFixed(v < 10 ? 2 : 1).replace('.', ',')} ${u[i]}`
}

export function formatDuration(start: string | null, end: string | null): string {
  if (!start || !end) return '—'
  const s = Math.max(0, Math.round((new Date(end).getTime() - new Date(start).getTime()) / 1000))
  if (s < 60) return `${s}s`
  const m = Math.floor(s / 60)
  if (m < 60) return `${m}min ${s % 60}s`
  return `${Math.floor(m / 60)}h ${m % 60}min`
}

export const STATUS_LABEL: Record<string, string> = {
  success: 'Sucesso', failed: 'Falhou', running: 'Em execução', pending: 'Pendente', expired: 'Expirado',
}
