import '@testing-library/jest-dom/vitest'
import { render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { BestEffortRanked } from '@/api/bestEfforts'
import { i18n } from '@/i18n/i18n'
import { HighlightBanner } from './HighlightBanner'
import { SuperlativeBar } from './SuperlativeBar'

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))

const longest = (id: string, sport_group: string, value_numeric: number, suspicious: boolean): BestEffortRanked => ({
  id,
  activity_id: id,
  category: 'sup_longest_distance',
  sport_group,
  value_numeric,
  achieved_at: '2025-06-01T08:00:00Z',
  rank: 1,
  suspicious,
})

const hrefs = () => screen.getAllByRole('link').map(link => link.getAttribute('href'))

describe('records with a probable measurement error', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
  })

  it('prefers the plausible superlative of another sport', () => {
    render(
      <SuperlativeBar
        records={[longest('faulty', 'running', 900000, true), longest('ride', 'cycling', 150000, false)]}
      />,
      { wrapper: MemoryRouter },
    )

    expect(hrefs()).toEqual(['/activities/ride'])
    expect(screen.queryByText('Suspicious')).not.toBeInTheDocument()
  })

  it('marks a superlative without a plausible alternative', () => {
    render(<SuperlativeBar records={[longest('faulty', 'running', 900000, true)]} />, { wrapper: MemoryRouter })

    expect(hrefs()).toEqual(['/activities/faulty'])
    expect(screen.getByText('Suspicious')).toBeInTheDocument()
  })

  it('shows no highlight for it', () => {
    const { container } = render(<HighlightBanner records={[longest('faulty', 'running', 900000, true)]} />, {
      wrapper: MemoryRouter,
    })

    expect(container).toBeEmptyDOMElement()
  })
})
