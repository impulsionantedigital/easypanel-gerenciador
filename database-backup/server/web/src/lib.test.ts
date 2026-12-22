import { keyPreview, formatSize } from './lib'

const at = new Date(2026, 0, 2, 3, 4, 5)

describe('keyPreview (mirrors Go BuildBackupKeyWithSuffix)', () => {
  const ts = new Date(2026, 11, 22, 3, 4, 5)
  const T = '2026-12-22_03-04-05-xxxxxx.sql.gz'
  const cases: [string, string, string, string, string][] = [
    ['', 'srv1', 'pg', 'app', `srv1/pg/app/${T}`],
    ['clientes/{banco}', 's', 'c', 'loja', `clientes/loja/loja/${T}`],
    ['/a//b/', 's', 'c', 'd', `a/b/d/${T}`],
    ['', 's/x', '..', 'a\\b', `s_x/_/a_b/${T}`],
    ['', 's', 'c', '.', `s/c/_/${T}`],
    ['{servidor}/{conexao}', '_central', 'c', 'd', `__central/c/d/${T}`],
    ['_central/x', 's', 'c', 'd', `__central/x/d/${T}`],
    ['a/../b', 's', 'c', 'd', `a/_/b/d/${T}`],
    ['a\\b', 's', 'c', 'd', `a_b/d/${T}`],
    [' / ', 's', 'c', 'd', `s/c/d/${T}`],
  ]
  it.each(cases)('tpl %j', (tpl, srv, conn, db, want) => {
    expect(keyPreview(tpl, srv, conn, db, ts)).toBe(want)
  })
})

describe('formatSize', () => {
  it('humanizes', () => {
    expect(formatSize(0)).toBe('—')
    expect(formatSize(1536)).toBe('1,50 KB')
  })
})
