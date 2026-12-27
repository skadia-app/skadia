import { render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import { resolveSportColor, type SportRef } from '@/lib/sportColors'
import ActivityMiniCard from '../ActivityMiniCard'

vi.mock('@/lib/useUnitFormatters', () => ({
  useUnitFormatters: () => ({ formatDistance: String, formatElevation: String }),
}))
vi.mock('@/lib/globalSportSettings', () => ({
  useSportColor: () => (sport: SportRef) => resolveSportColor({ 'cycling:road': '#123456' }, sport),
}))

describe('ActivityMiniCard', () => {
  it('colors the activity by its sub-sport', () => {
    render(
      <MemoryRouter>
        <ActivityMiniCard
          activity={{ id: 'a1', title: 'Road loop', sport_type: 'cycling', sub_type: 'road' }}
          photoCount={1}
        />
      </MemoryRouter>,
    )
    const badge = screen.getByText('Radfahren')
    expect(badge.querySelector('span')).toHaveStyle({ backgroundColor: '#123456' })
  })
})
