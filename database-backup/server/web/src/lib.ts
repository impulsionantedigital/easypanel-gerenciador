import parser from 'cron-parser'

const pad = (n: number) => String(n).padStart(2, '0')

export function stamp(d: Date): string {
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}_${pad(d.getHours())}-${pad(d.getMinutes())}-${pad(d.getSeconds())}`
}

const seg = (s: string) => s.replace(/[/\\]/g, '_')
const fixSeg = (s: string) => (s === '' || s === '.' || s === '..' ? '_' : s)

/** Mirrors the server's key construction; the random suffix is shown as xxxxxx. */
export function keyPreview(tpl: string, server: string, connection: string, database: string, at: Date = new Date()): string {
  const t = tpl === '' ? '{servidor}/{conexao}' : tpl
  const folder = t
    .replace(/\{servidor\}/g, seg(server))
    .replace(/\{conexao\}/g, seg(connection))
    .replace(/\{banco\}/g, seg(database))
  const segs = folder.split('/').map(fixSeg)
  if (segs[0] === '_central') segs[0] = '__central'
  return `${segs.join('/')}/${fixSeg(seg(database))}/${stamp(at)}-xxxxxx.sql.gz`
}

export function cronError(expr: string): string | null {
  if (expr.trim().split(/\s+/).length !== 5) return 'Use 5 campos: minuto hora dia mês dia-da-semana'
  try {
    parser.parseExpression(expr)
    return null
  } catch (e) {
    return 'Expressão cron inválida' + (e instanceof Error && e.message ? ` (${e.message})` : '')
  }
}

export function nextRuns(expr: string, n = 3, from: Date = new Date()): Date[] {
  if (cronError(expr)) return []
  const it = parser.parseExpression(expr, { currentDate: from })
  return Array.from({ length: n }, () => it.next().toDate())
}

export function formatDate(iso: string | Date | null | undefined): string {
  if (!iso) return '—'
  const d = typeof iso === 'string' ? new Date(iso) : iso
  return new Intl.DateTimeFormat('pt-BR', { dateStyle: 'short', timeStyle: 'medium' }).format(d)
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
