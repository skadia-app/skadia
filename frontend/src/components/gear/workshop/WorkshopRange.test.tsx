import { fireEvent, render, screen, within } from '@testing-library/react'
import { MemoryRouter, useLocation, useNavigate } from 'react-router-dom'
import { describe, expect, it } from 'vitest'
import { useWorkshopSelection, workshopLocation } from './selection'
import { ReferenceDate, UsagePeriod } from './WorkshopRange'

const now = new Date('2026-12-31T23:30:00.000Z')

function TestPage({ noActivities = false, activityTitle }: { noActivities?: boolean; activityTitle?: string }) {
  const state = useWorkshopSelection('Europe/Berlin', now)
  const location = useLocation()
  const navigate = useNavigate()
  return (
    <>
      <UsagePeriod state={state} zone="Europe/Berlin" scope="equipment" noActivities={noActivities} />
      <ReferenceDate
        state={state}
        zone="Europe/Berlin"
        snapshotAt="2026-03-28T23:30:00Z"
        activityTitle={activityTitle}
      />
      <output aria-label="Query">{JSON.stringify(state.range)}</output>
      <output aria-label="Search">{location.search}</output>
      <button
        type="button"
        onClick={() =>
          navigate({ search: workshopLocation(location.search, { gear: 'other', part: null }).toString() })
        }
      >
        Switch
      </button>
      <button type="button" onClick={() => navigate(-1)}>
        Back
      </button>
    </>
  )
}

function show(search = '', noActivities = false) {
  return render(
    <MemoryRouter initialEntries={[`/gear?gear=first&part=selected&tab=components${search}`]}>
      <TestPage noActivities={noActivities} />
    </MemoryRouter>,
  )
}

const selection = () => JSON.parse(screen.getByLabelText('Query').textContent ?? '{}')
const searchParams = () => new URLSearchParams(screen.getByLabelText('Search').textContent ?? '')
const usage = () => screen.getByRole('combobox', { name: /usage period|nutzung/i })
const apply = () => fireEvent.click(screen.getByRole('button', { name: /apply|anwenden/i }))

describe('Workshop range navigation', () => {
  it('uses the workshop calendar for preset dates and keeps the range across equipment changes', () => {
    show()
    fireEvent.change(usage(), { target: { value: 'last30' } })
    expect(selection()).toEqual({ from: '2026-12-03', through: '2027-01-01' })
    fireEvent.change(usage(), { target: { value: 'thisYear' } })
    expect(selection()).toEqual({ from: '2027-01-01', through: '2027-12-31' })
    fireEvent.click(screen.getByRole('button', { name: 'Switch' }))
    expect(searchParams().get('gear')).toBe('other')
    expect(searchParams().has('part')).toBe(false)
    expect(searchParams().get('tab')).toBe('components')
    expect(selection()).toEqual({ from: '2027-01-01', through: '2027-12-31' })
    fireEvent.click(screen.getByRole('button', { name: 'Back' }))
    expect(searchParams().get('part')).toBe('selected')
  })

  it('validates the custom range before replacing the selection and returns focus on close', () => {
    show('&asOf=2026-05-01')
    const trigger = usage()
    trigger.focus()
    fireEvent.change(trigger, { target: { value: 'custom' } })
    const dialog = within(screen.getByRole('dialog'))
    fireEvent.change(dialog.getByLabelText(/^(from|von)$/i), { target: { value: '2026-03-30' } })
    fireEvent.change(dialog.getByLabelText(/^(through|bis)$/i), { target: { value: '2026-03-29' } })
    apply()
    expect(dialog.getByRole('alert')).toBeTruthy()
    expect(selection()).toEqual({ asOf: '2026-05-01' })
    fireEvent.change(dialog.getByLabelText(/^(from|von)$/i), { target: { value: '2026-03-29' } })
    apply()
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(document.activeElement).toBe(trigger)
    expect(selection()).toEqual({ from: '2026-03-29', through: '2026-03-29', asOf: '2026-05-01' })
    fireEvent.click(screen.getByRole('button', { name: /reset usage period|zeitraum zurücksetzen/i }))
    expect(selection()).toEqual({ asOf: '2026-05-01' })
  })

  it('names the activity a snapshot was opened from', () => {
    render(
      <MemoryRouter initialEntries={['/gear?gear=first&activity=ride']}>
        <TestPage activityTitle="Abendrunde" />
      </MemoryRouter>,
    )
    expect(
      screen.getByRole('button', {
        name: /^(Ausstattung bei „Abendrunde“ · 29\.03\.2026|Equipment at “Abendrunde” · Mar 29, 2026)$/,
      }),
    ).toBeTruthy()
  })

  it('changes an activity-linked snapshot independently of the range', () => {
    show('&from=2026-01-01&through=2026-12-31&activity=ride&asOf=2026-05-01')
    expect(selection()).toEqual({ from: '2026-01-01', through: '2026-12-31', activity: 'ride' })
    fireEvent.click(screen.getByRole('button', { name: /activity start|aktivitätsstart/i }))
    const day = within(screen.getByRole('dialog')).getByLabelText(/snapshot date|stichtag/i)
    expect(day.getAttribute('max')).toBe('2027-01-01')
    expect(day).toHaveProperty('value', '2026-03-29')
    apply()
    expect(selection()).toEqual({ from: '2026-01-01', through: '2026-12-31', asOf: '2026-03-29' })
    expect(searchParams().has('activity')).toBe(false)
    fireEvent.click(screen.getByRole('button', { name: /current equipment|aktuelle ausstattung/i }))
    expect(selection()).toEqual({ from: '2026-01-01', through: '2026-12-31' })
  })

  it('explains what the range covers and offers a visible reset only for a changed range', () => {
    show()
    expect(
      screen.getByText(/due maintenance always refers to today|fällige wartung gilt immer für heute/i),
    ).toBeTruthy()
    expect(screen.queryByRole('button', { name: /reset usage period|zeitraum zurücksetzen/i })).toBeNull()
    fireEvent.change(usage(), { target: { value: 'thisYear' } })
    expect(screen.getByRole('button', { name: /reset usage period|zeitraum zurücksetzen/i })).toHaveTextContent(
      /^(Reset|Zurücksetzen)$/,
    )
  })

  it('says when the range has no activities', () => {
    const { unmount } = show('&period=thisYear')
    expect(screen.queryByText(/no activities in this period|keine aktivitäten im zeitraum/i)).toBeNull()
    unmount()
    show('&period=thisYear', true)
    expect(screen.getByText(/no activities in this period|keine aktivitäten im zeitraum/i)).toBeTruthy()
  })

  it('does not blame a period when nothing was ever recorded', () => {
    show('', true)
    expect(screen.getByText(/no activities assigned yet|noch keine aktivitäten/i)).toBeTruthy()
  })
})
