import '@testing-library/jest-dom/vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { I18nProvider } from '@/i18n/I18nProvider'
import { i18n } from '@/i18n/i18n'
import ZoneTable, { type ZoneRow } from './ZoneTable'

const changes = vi.fn()

function Zones({ initial, speed = false }: { initial: number[]; speed?: boolean }) {
  const [rows, setRows] = useState<ZoneRow[]>(initial.map((high, i) => ({ name: `Z${i + 1}`, high })))
  return (
    <ZoneTable
      rows={rows}
      onChange={next => {
        changes(next.map(row => row.high))
        setRows(next)
      }}
      unit={speed ? 'km/h' : 'bpm'}
      convertMpsToKmh={speed}
    />
  )
}

function renderZones(initial: number[], speed = false) {
  render(
    <I18nProvider>
      <Zones initial={initial} speed={speed} />
    </I18nProvider>,
  )
}

const bound = (zone: number) => screen.getByLabelText(`Upper bound for zone ${zone}`)
const add = () => screen.getByRole('button', { name: '+ Add zone' })

describe('ZoneTable entry', () => {
  beforeEach(async () => {
    vi.clearAllMocks()
    await i18n.changeLanguage('en')
  })

  it('takes the bound over while it is typed and keeps the typed text', async () => {
    renderZones([120, 140, 160, 9999])

    await userEvent.clear(bound(1))
    expect(bound(1)).toHaveValue(null)
    expect(changes).not.toHaveBeenCalled()
    await userEvent.type(bound(1), '130')

    expect(bound(1)).toHaveValue(130)
    expect(changes).toHaveBeenLastCalledWith([130, 140, 160, 9999])
  })

  it('returns to the bound it had when the field is left empty', async () => {
    renderZones([120, 140, 9999])

    await userEvent.clear(bound(1))
    await userEvent.type(bound(1), '13')
    await userEvent.clear(bound(1))
    await userEvent.tab()

    expect(bound(1)).toHaveValue(120)
    expect(changes).toHaveBeenLastCalledWith([120, 140, 9999])
  })

  it('accepts decimals for a speed bound', async () => {
    renderZones([2, 3, 9999], true)

    await userEvent.clear(bound(1))
    await userEvent.type(bound(1), '8.5')
    await userEvent.tab()

    expect(bound(1)).toHaveValue(8.5)
    expect(changes).toHaveBeenLastCalledWith([expect.closeTo(2.361, 3), 3, 9999])
  })

  it('marks a bound that is not above the one before and leaves the other zones alone', async () => {
    renderZones([120, 140, 160, 9999])

    await userEvent.clear(bound(2))
    await userEvent.type(bound(2), '110')

    expect(changes).toHaveBeenLastCalledWith([120, 110, 160, 9999])
    expect(bound(2)).toHaveAttribute('aria-invalid', 'true')
    expect(bound(2)).toHaveAccessibleDescription('Must be above 120')
    expect(bound(3)).not.toHaveAttribute('aria-invalid')
  })

  it.each([
    ['0', 'Must be above 120'],
    ['-5', 'Must be above 120'],
    ['10000', 'Must be below 9999'],
  ])('keeps the impossible bound %s in the field and says what is wrong', async (value, message) => {
    renderZones([120, 140, 160, 9999])

    await userEvent.clear(bound(2))
    await userEvent.type(bound(2), value)
    await userEvent.tab()

    expect(bound(2)).toHaveValue(Number(value))
    expect(bound(2)).toHaveAccessibleDescription(message)
  })

  it('accepts 0 as the first bound, but not a negative one', async () => {
    renderZones([0, 120, 9999])
    expect(bound(1)).not.toHaveAttribute('aria-invalid')
    expect(bound(2)).not.toHaveAttribute('aria-invalid')

    await userEvent.clear(bound(1))
    await userEvent.type(bound(1), '-5')

    expect(bound(1)).toHaveAttribute('aria-invalid', 'true')
  })

  it('takes the mark away while the bound is corrected', async () => {
    renderZones([120, 110, 160, 9999])
    expect(bound(2)).toHaveAttribute('aria-invalid', 'true')

    await userEvent.clear(bound(2))
    await userEvent.type(bound(2), '130')

    expect(bound(2)).not.toHaveAttribute('aria-invalid')
    expect(bound(2)).toHaveFocus()
  })

  it('adds a zone above the last bounded one and keeps the new one open', async () => {
    renderZones([120, 140, 9999])

    await userEvent.click(add())

    expect(changes).toHaveBeenLastCalledWith([120, 140, 150, 9999])
    expect(bound(3)).toHaveValue(150)
    expect(screen.queryByLabelText('Upper bound for zone 4')).not.toBeInTheDocument()
  })

  it('shows the button that removes a zone without hovering', () => {
    renderZones([120, 140, 9999])

    expect(screen.getByRole('button', { name: 'Remove zone 2' })).not.toHaveClass('opacity-0')
  })
})
