import { render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { Gear, GearCostSummary } from '@/api/types'
import { i18n } from '@/i18n/i18n'
import GearDataTab from './GearDataTab'

const user = vi.hoisted(() => ({ locale: 'de', units: 'metric' }))
vi.mock('@/providers/UserProvider', () => ({ useUser: () => user }))
vi.mock('@/components/GearDocumentSection', () => ({ default: () => null }))
vi.mock('./GearImages', () => ({ GearImagesSection: () => null }))

const gear = { id: 'bike', name: 'Trail bike', total_distance_m: 0 } as Gear
const summary: GearCostSummary = {
  gear_id: 'bike',
  user_id: 'owner',
  name: 'Trail bike',
  total_cost: 3250.5,
  currency: 'EUR',
  cost_per_km: 3.3163,
  cost_per_hour: 43.1,
}

beforeEach(async () => {
  user.locale = 'de'
  user.units = 'metric'
  await i18n.changeLanguage('de')
})

describe('GearDataTab costs', () => {
  it('formats amounts in the number and currency format of the user', () => {
    render(<GearDataTab gear={gear} costSummary={summary} />)
    expect(screen.getByText('3.250,50 €')).toBeTruthy()
    expect(screen.getByText('Kosten pro 100 km').nextElementSibling?.textContent).toMatch(/^331,63\s€$/)
    expect(screen.getByText('Kosten pro Stunde').nextElementSibling?.textContent).toMatch(/^43,10\s€$/)
    expect(screen.queryByText(/EUR/)).toBeNull()
  })

  it('keeps an amount readable when the stored currency is no valid code', () => {
    render(<GearDataTab gear={gear} costSummary={{ ...summary, currency: 'Euro' }} />)
    expect(screen.getByText('3.250,50 Euro')).toBeTruthy()
  })

  it('shows no total for several currencies', () => {
    render(<GearDataTab gear={gear} costSummary="mixedCurrencies" />)
    expect(screen.getByText(/mehreren Währungen/)).toBeTruthy()
    expect(screen.queryByText(/€/)).toBeNull()
  })
})
