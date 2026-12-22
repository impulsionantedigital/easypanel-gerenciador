import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import CronField from './CronField'

describe('CronField', () => {
  it('preset "A cada 6h" emits 0 */6 * * *', async () => {
    const onChange = vi.fn()
    render(<CronField value="0 2 * * *" onChange={onChange} />)
    await userEvent.selectOptions(screen.getByLabelText('Agendamento'), 'A cada 6h')
    expect(onChange).toHaveBeenCalledWith('0 */6 * * *')
  })

  it('invalid expression shows an error and does not call onChange', async () => {
    const onChange = vi.fn()
    render(<CronField value="" onChange={onChange} />)
    await userEvent.type(screen.getByLabelText('Expressão cron'), 'foo bar')
    expect(screen.getByRole('alert')).toBeInTheDocument()
    expect(onChange).not.toHaveBeenCalled()
  })

  it('valid custom expression calls onChange and previews next runs', async () => {
    const onChange = vi.fn()
    render(<CronField value="" onChange={onChange} tz="UTC" />)
    await userEvent.type(screen.getByLabelText('Expressão cron'), '30 4 * * *')
    expect(onChange).toHaveBeenLastCalledWith('30 4 * * *')
    expect(screen.getByText(/Próximas/)).toBeInTheDocument()
  })

  it('empty custom value is invalid', async () => {
    const onChange = vi.fn()
    const onValidity = vi.fn()
    render(<CronField value="" onChange={onChange} onValidity={onValidity} />)
    const input = screen.getByLabelText('Expressão cron')
    await userEvent.type(input, '5')
    await userEvent.clear(input)
    expect(screen.getByRole('alert')).toBeInTheDocument()
    expect(onValidity).toHaveBeenLastCalledWith(false)
    expect(onChange).not.toHaveBeenCalled()
  })

  it('labels the preview with the server timezone', () => {
    render(<CronField value="0 2 * * *" onChange={() => {}} tz="America/Sao_Paulo" />)
    expect(screen.getByText(/fuso do servidor: America\/Sao_Paulo/)).toBeInTheDocument()
  })

  it('does not render the preview until the timezone is known', () => {
    render(<CronField value="0 2 * * *" onChange={() => {}} />)
    expect(screen.queryByText(/Próximas/)).not.toBeInTheDocument()
  })

  it('falls back to "fuso indisponível" for a rejected timezone', () => {
    render(<CronField value="0 2 * * *" onChange={() => {}} tz="Nope/Zone" />)
    expect(screen.getByText(/fuso indisponível/)).toBeInTheDocument()
  })
})
