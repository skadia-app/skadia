import '@testing-library/jest-dom'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { SegmentStanding, type SegmentStandingProps } from './SegmentStanding'

const full: SegmentStandingProps = { place: 4, people: 23, bestTime: 462, entryTime: 462, gap: 31, ownTimes: 38 }

/** The figures as "label: value", in the order of the page. */
function figures(props: SegmentStandingProps) {
  const { container } = render(<SegmentStanding {...props} />)
  return [...container.querySelectorAll('dl > div')].map(
    figure => `${figure.querySelector('dt')?.textContent}: ${figure.querySelector('dd')?.textContent}`,
  )
}

describe('SegmentStanding', () => {
  afterEach(async () => {
    cleanup()
    await i18n.changeLanguage('de')
  })

  it('shows place, best time, gap and number of times', () => {
    expect(figures(full)).toEqual([
      'Dein Platz: 4 von 23 Personen',
      'Deine Bestzeit: 7:42',
      'Rückstand auf Platz 1: +0:31',
      'Deine Zeiten: 38',
    ])
  })

  it('names the time of the place when a private time is faster', () => {
    expect(figures({ place: 2, people: 5, bestTime: 45, entryTime: 48, gap: 3, ownTimes: 2 })).toEqual([
      'Dein Platz mit 0:48: 2 von 5 Personen',
      'Deine Bestzeit: 0:45',
      'Rückstand auf Platz 1: +0:03',
      'Deine Zeiten: 2',
    ])
  })

  it('shows no gap in first place, and +0:00 for the same time in second place', () => {
    expect(figures({ ...full, place: 1, gap: 0 }).join()).not.toContain('Rückstand')
    expect(figures({ ...full, place: 2, gap: 0 })).toContain('Rückstand auf Platz 1: +0:00')
  })

  it.each([
    ['without an entry', { bestTime: 45, ownTimes: 3 }],
    ['as the only person', { place: 1, people: 1, bestTime: 45, entryTime: 45, gap: 0, ownTimes: 3 }],
  ])('leaves out place and gap %s', (_case, props) => {
    expect(figures(props)).toEqual(['Deine Bestzeit: 0:45', 'Deine Zeiten: 3'])
  })

  it('shows only the number when no time is ranked, and nothing without own times', () => {
    expect(figures({ ownTimes: 2 })).toEqual(['Deine Zeiten: 2'])
    expect(figures({ ownTimes: 0, isLoading: true })).toEqual([])
  })

  it('marks place and gap as loading while the own figures are there', () => {
    expect(figures({ bestTime: 45, ownTimes: 3, isLoading: true })).toEqual([
      'Dein Platz: Lade Bestenliste...',
      'Deine Bestzeit: 0:45',
      'Rückstand auf Platz 1: Lade Bestenliste...',
      'Deine Zeiten: 3',
    ])
  })

  it('offers another try in the place of a leaderboard that failed', () => {
    const onRetry = vi.fn()
    const shown = figures({ bestTime: 45, ownTimes: 3, isError: true, onRetry })
    expect(shown.slice(1)).toEqual(['Deine Bestzeit: 0:45', 'Deine Zeiten: 3'])
    expect(screen.getByRole('alert')).toHaveTextContent('Die Bestenliste konnte nicht geladen werden.')
    fireEvent.click(screen.getByRole('button', { name: 'Erneut versuchen' }))
    expect(onRetry).toHaveBeenCalledOnce()
  })

  it('keeps a known place when a later answer fails', () => {
    expect(figures({ ...full, isError: true })).toHaveLength(4)
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it.each([
    ['en', 'Your place: 4 of 23 people'],
    ['fr', 'Ta place: 4 sur 23 personnes'],
    ['it', 'Il tuo posto: 4 su 23 persone'],
    ['es', 'Tu puesto: 4 de 23 personas'],
  ])('is translated: %s', async (language, place) => {
    await i18n.changeLanguage(language)
    expect(figures(full)[0]).toBe(place)
  })
})
