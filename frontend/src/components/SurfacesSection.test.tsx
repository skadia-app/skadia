import '@testing-library/jest-dom/vitest'
import { act, cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import SurfacesSection from './SurfacesSection'

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'en', units: 'metric' }),
}))

vi.mock('@/lib/useActiveJobs', () => ({
  useActiveJobs: () => ({ isJobActiveForEntity: () => false }),
}))

const summary = {
  surfaces: [
    { type: 'paving_stones', length_m: 700, percentage: 70 },
    { type: 'asphalt', length_m: 300, percentage: 30 },
  ],
  highways: [{ type: 'cycleway', length_m: 1000, percentage: 100 }],
  surface_ranges: null,
  highway_ranges: null,
}

describe('SurfacesSection', () => {
  afterEach(cleanup)

  it('relabels raw surface and highway types after a runtime language switch without changing colors', async () => {
    await i18n.changeLanguage('en')
    const { container } = render(<SurfacesSection summary={summary} />)

    const dotColors = () =>
      Array.from(container.querySelectorAll<HTMLElement>('span.rounded-full')).map(el => el.style.backgroundColor)
    const colorsBefore = dotColors()

    expect(screen.getByText(i18n.t('surfaceConstants.surfaces.pavingStones'))).toBeInTheDocument()
    expect(screen.getByText(i18n.t('surfaceConstants.highways.cycleway'))).toBeInTheDocument()
    expect(colorsBefore.every(color => color !== '')).toBe(true)

    await act(async () => {
      await i18n.changeLanguage('de')
    })

    expect(screen.getByText('Pflaster')).toBeInTheDocument()
    expect(screen.getByText('Radweg')).toBeInTheDocument()
    expect(screen.queryByText(i18n.t('surfaceConstants.surfaces.pavingStones', { lng: 'en' }))).not.toBeInTheDocument()
    expect(dotColors()).toEqual(colorsBefore)
  })
})
