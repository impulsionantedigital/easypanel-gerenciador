import { keyPreview, formatSize } from './lib'

const at = new Date(2026, 0, 2, 3, 4, 5)

describe('keyPreview', () => {
  it('builds folder/banco/timestamp-xxxxxx.sql.gz', () => {
    expect(keyPreview('clientes/{banco}', 's', 'c', 'loja', at)).toBe('clientes/loja/loja/2026-01-02_03-04-05-xxxxxx.sql.gz')
  })
  it('uses {servidor}/{conexao} for an empty template', () => {
    expect(keyPreview('', 'srv', 'con', 'db', at)).toBe('srv/con/db/2026-01-02_03-04-05-xxxxxx.sql.gz')
  })
  it('sanitizes values and reserved segments', () => {
    expect(keyPreview('{servidor}', 'a/b\\c', 'c', '..', at)).toBe('a_b_c/_/2026-01-02_03-04-05-xxxxxx.sql.gz')
    expect(keyPreview('_central/x', 's', 'c', 'd', at)).toBe('__central/x/d/2026-01-02_03-04-05-xxxxxx.sql.gz')
    expect(keyPreview('a//b/./c', 's', 'c', 'd', at)).toBe('a/_/b/_/c/d/2026-01-02_03-04-05-xxxxxx.sql.gz')
  })
})

describe('formatSize', () => {
  it('humanizes', () => {
    expect(formatSize(0)).toBe('—')
    expect(formatSize(1536)).toBe('1,50 KB')
  })
})
