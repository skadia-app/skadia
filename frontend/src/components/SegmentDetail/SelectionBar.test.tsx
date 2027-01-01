import '@testing-library/jest-dom/vitest'
import { fireEvent, render, screen, within } from '@testing-library/react'
import { useState } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { NO_FILTERS, resolveSelection, type SelectionSources, type SelectionWishes } from '@/lib/segmentSelection'
import { SelectionBar } from './SelectionBar'

const TODAY = '2026-08-14'

function ride(id: string, more: object = {}) {
  return {
    id,
    activity_id: `ride-${id}`,
    started_at: '2026-05-10T10:00:00Z',
    sport_type: 'cycling',
    leaderboard_sport_type: 'cycling',
    sub_type: 'road',
    is_reverse: false,
    ...more,
  }
}
const segment: SelectionSources['segment'] = { segment_type: 'standard', course_kind: 'line', visibility: 'public' }
const many: SelectionSources = {
  segment,
  signedIn: true,
  own: [
    ride('a', { gear_id: 'gear-a', gear_name: 'Amber Gravelbike' }),
    ride('b', { is_reverse: true }),
    ride('c', { sport_type: 'running', leaderboard_sport_type: 'running' }),
    ride('d', { is_electric: true }),
  ],
  filterable: true,
}

const onChange = vi.fn()
function Bar({ sources, initial }: { sources: SelectionSources; initial: SelectionWishes }) {
  const [wishes, setWishes] = useState(initial)
  const change = (next: SelectionWishes) => {
    onChange(next)
    setWishes(prev => ({ ...prev, ...next }))
  }
  return (
    <SelectionBar
      segment={segment}
      resolved={resolveSelection(sources, wishes, TODAY)}
      onChange={change}
      onReset={() => change(NO_FILTERS)}
    />
  )
}
const show = (initial: SelectionWishes = {}, sources = many) => render(<Bar sources={sources} initial={initial} />)

function screenIsWide(matches: boolean) {
  vi.stubGlobal('matchMedia', () => ({ matches, addEventListener: () => {}, removeEventListener: () => {} }))
}

beforeEach(async () => {
  onChange.mockReset()
  await i18n.changeLanguage('de')
})
afterEach(() => vi.unstubAllGlobals())

describe('SelectionBar on a wide screen', () => {
  beforeEach(() => screenIsWide(true))

  it('shows the fields with a choice and passes on what is chosen', () => {
    show()
    expect(screen.getAllByRole('combobox').map(field => field.closest('label')?.firstChild?.textContent)).toEqual([
      'Sportart',
      'E-Bike',
      'Richtung',
      'Ausrüstung',
    ])
    fireEvent.change(screen.getByLabelText('Ausrüstung'), { target: { value: 'none' } })
    expect(onChange).toHaveBeenLastCalledWith({ gear: 'none' })
    fireEvent.change(screen.getByLabelText('Ausrüstung'), { target: { value: '' } })
    expect(onChange).toHaveBeenLastCalledWith({ gear: undefined })
  })

  it('has only the period where there is nothing else to choose', () => {
    show({}, { ...many, own: [ride('a')] })
    expect(screen.queryByRole('combobox')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Gesamt' })).toHaveAttribute('aria-pressed', 'true')
  })

  it('sets a period with one click, resets it and keeps the focus on the selection', () => {
    show()
    expect(screen.queryByRole('button', { name: 'Zurücksetzen' })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Dieses Jahr' }))
    expect(screen.getByRole('button', { name: 'Dieses Jahr' })).toHaveAttribute('aria-pressed', 'true')
    fireEvent.click(screen.getByRole('button', { name: 'Zurücksetzen' }))
    expect(screen.getByRole('button', { name: 'Gesamt' })).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByRole('region', { name: 'Auswahl' })).toHaveFocus()
  })

  it('takes days from the calendar and shows them', () => {
    show()
    const button = screen.getByRole('button', { name: 'Von – bis' })
    fireEvent.click(button)
    expect(button).toHaveAttribute('aria-expanded', 'true')
    fireEvent.click(screen.getByRole('button', { name: 'Letztes Jahr' }))
    expect(onChange).toHaveBeenCalledWith({ period: { from: expect.any(String), to: expect.any(String) } })
    expect(button).toHaveAttribute('aria-expanded', 'false')
    expect(button).toHaveAttribute('aria-pressed', 'true')
    expect(button).toHaveTextContent(/^01\.01\.\d{4} – 31\.12\.\d{4}$/)
  })

  it('has no field for the gear while the leaderboard is open', () => {
    show({ tab: 'leaderboard', gear: 'gear-a' })
    expect(screen.queryByLabelText('Ausrüstung')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Zurücksetzen' })).not.toBeInTheDocument()
  })
})

describe('SelectionBar on a narrow screen', () => {
  beforeEach(() => screenIsWide(false))

  it('names sport and direction and counts the filters in effect', () => {
    const { unmount } = show({ gear: 'gear-a', electric: 'exclude_electric' })
    expect(screen.getByText('Radfahren, Streckenrichtung')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Filter (2)' })).toBeInTheDocument()
    unmount()
    show({ gear: 'gear-a', tab: 'leaderboard' })
    expect(screen.getByRole('button', { name: 'Filter' })).toBeInTheDocument()
  })

  it('has neither filters nor the line without a choice', () => {
    show({}, { ...many, own: [ride('a')] })
    expect(screen.getAllByRole('button').map(button => button.textContent)).toEqual(['Gesamt'])
    expect(screen.queryByText(/Radfahren/)).not.toBeInTheDocument()
  })

  it('closes the sheet of the period with the choice', () => {
    show()
    screen.getByRole('button', { name: 'Gesamt' }).focus()
    fireEvent.click(screen.getByRole('button', { name: 'Gesamt' }))
    const sheet = screen.getByRole('dialog', { name: 'Zeitraum' })
    fireEvent.click(within(sheet).getByRole('button', { name: 'Gestern' }))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Gestern' })).toHaveFocus()
  })

  it('keeps the sheet of the filters open for several choices', () => {
    show()
    fireEvent.click(screen.getByRole('button', { name: 'Filter' }))
    const sheet = screen.getByRole('dialog', { name: 'Filter' })
    fireEvent.change(within(sheet).getByLabelText('E-Bike'), { target: { value: 'only_electric' } })
    fireEvent.change(within(sheet).getByLabelText('Sportart'), { target: { value: 'running' } })
    expect(onChange).toHaveBeenCalledTimes(2)
    fireEvent.click(within(sheet).getByRole('button', { name: 'Fertig' }))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })
})
