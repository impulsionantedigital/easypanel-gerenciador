import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import RestoreModal from './RestoreModal'
import type { Agent, Job } from '../types'

const job = { id: 7, database: 'loja', kind: 'backup', status: 'success' } as Job
const agents: Agent[] = [
  { id: 1, name: 'srv1', online: true, version: '1', last_seen: null, revoked: false, connections: [
    { name: 'pg-main', type: 'postgres', server_version: '16', databases: ['loja', 'outro'] },
    { name: 'my-main', type: 'mysql', server_version: '8', databases: ['x'] },
    { name: 'pg-broken', type: 'postgres', server_version: '', databases: [], error: 'timeout' },
  ] },
  { id: 2, name: 'srv-revogado', online: false, version: '1', last_seen: null, revoked: true, connections: [
    { name: 'pg-old', type: 'postgres', server_version: '14', databases: ['a'] },
  ] },
]

describe('RestoreModal', () => {
  it('enables the button only when the typed text equals the database name', async () => {
    render(<RestoreModal job={job} dbType="postgres" agents={agents} onClose={() => {}} onDone={() => {}} />)
    const btn = screen.getByRole('button', { name: 'Restaurar' })
    expect(btn).toBeDisabled()
    const input = screen.getByLabelText(/Digite o nome do banco/)
    await userEvent.type(input, 'lojA')
    expect(btn).toBeDisabled()
    await userEvent.clear(input)
    await userEvent.type(input, 'loja')
    expect(btn).toBeEnabled()
    expect(screen.getByText(/será apagado e recriado/)).toHaveTextContent('O banco loja será apagado e recriado. Pare a aplicação que usa este banco antes de restaurar')
  })

  it('lists only connections of the same db_type without error, from non-revoked agents', () => {
    render(<RestoreModal job={job} dbType="postgres" agents={agents} onClose={() => {}} onDone={() => {}} />)
    const opts = Array.from(screen.getByLabelText('Conexão').querySelectorAll('option')).map((o) => o.textContent)
    expect(opts).toHaveLength(1)
    expect(opts[0]).toContain('pg-main')
    expect(screen.queryByText(/srv-revogado/)).not.toBeInTheDocument()
  })

  it('"Novo nome" path enables only on an exact match of the new name', async () => {
    const j = { ...job, database: 'outra-base' } as Job
    render(<RestoreModal job={j} dbType="postgres" agents={agents} onClose={() => {}} onDone={() => {}} />)
    const btn = screen.getByRole('button', { name: 'Restaurar' })
    const name = screen.getByLabelText('Novo nome do banco')
    await userEvent.clear(name)
    await userEvent.type(name, 'novo_db')
    await userEvent.type(screen.getByLabelText(/Digite o nome do banco/), 'novo_d')
    expect(btn).toBeDisabled()
    await userEvent.type(screen.getByLabelText(/Digite o nome do banco/), 'b')
    expect(btn).toBeEnabled()
    await userEvent.type(name, 'x')
    expect(btn).toBeDisabled()
  })

  it('reacts to agents arriving after mount', () => {
    const { rerender } = render(<RestoreModal job={job} dbType="postgres" agents={[]} onClose={() => {}} onDone={() => {}} />)
    expect(screen.queryByLabelText('Conexão')).not.toBeInTheDocument()
    rerender(<RestoreModal job={job} dbType="postgres" agents={agents} onClose={() => {}} onDone={() => {}} />)
    expect(screen.getByLabelText('Conexão')).toHaveValue('pg-main')
    expect(screen.getByLabelText('Banco de destino')).toHaveValue('loja')
  })

  it('disables restore with no fallback when the selected agent disappears', async () => {
    const two: Agent[] = [agents[0], { ...agents[0], id: 3, name: 'srv3' }]
    const { rerender } = render(<RestoreModal job={job} dbType="postgres" agents={two} onClose={() => {}} onDone={() => {}} />)
    await userEvent.selectOptions(screen.getByLabelText('Servidor'), '3')
    await userEvent.type(screen.getByLabelText(/Digite o nome do banco/), 'loja')
    const btn = screen.getByRole('button', { name: 'Restaurar' })
    expect(btn).toBeEnabled()
    rerender(<RestoreModal job={job} dbType="postgres" agents={[agents[0]]} onClose={() => {}} onDone={() => {}} />)
    expect(btn).toBeDisabled()
    expect(screen.getByLabelText('Servidor')).toHaveValue('')
    expect(screen.getByText(/escolha o destino novamente/)).toBeInTheDocument()
  })

  it('clears the confirmation when an unselected default shifts after a refetch', async () => {
    const { rerender } = render(<RestoreModal job={job} dbType="postgres" agents={[agents[0]]} onClose={() => {}} onDone={() => {}} />)
    await userEvent.type(screen.getByLabelText(/Digite o nome do banco/), 'loja')
    expect(screen.getByRole('button', { name: 'Restaurar' })).toBeEnabled()
    const first: Agent = { ...agents[0], id: 9, name: 'novo' }
    rerender(<RestoreModal job={job} dbType="postgres" agents={[first, agents[0]]} onClose={() => {}} onDone={() => {}} />)
    expect(screen.getByLabelText(/Digite o nome do banco/)).toHaveValue('')
    expect(screen.getByRole('button', { name: 'Restaurar' })).toBeDisabled()
  })
})
