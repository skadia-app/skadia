import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { GearComponent } from '@/api/types'
import { i18n } from '@/i18n/i18n'
import ComponentsList from './ComponentsList'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'de', units: 'metric' }) }))
vi.mock('@/lib/gearSchema', async importOriginal => {
  const { gearSchema } = await import('@/lib/generatedGearSchema')
  return { ...(await importOriginal<typeof import('@/lib/gearSchema')>()), useGearSchema: () => gearSchema }
})

const component = (overrides: Partial<GearComponent>): GearComponent =>
  ({
    id: 'chain',
    gear_id: 'bike',
    name: 'Spare chain',
    type: 'bike.chain',
    total_distance_m: 1200,
    total_elevation_gain_m: 0,
    total_elevation_loss_m: 0,
    total_moving_time_s: 0,
    total_time_s: 0,
    total_activities: 0,
    is_retired: false,
    status: 'active',
    ...overrides,
  }) as GearComponent

function show(components: GearComponent[], currency?: string) {
  render(
    <QueryClientProvider client={new QueryClient()}>
      <ComponentsList gearId="bike" gearType="bike" currency={currency} components={components} />
    </QueryClientProvider>,
  )
}

beforeEach(async () => {
  await i18n.changeLanguage('de')
})

describe('ComponentsList', () => {
  it('names catalog types by their label and keeps a free-text type as entered', () => {
    show([component({}), component({ id: 'bell', name: 'Bell', type: 'Klingel' })])
    expect(screen.getByText('Kette')).toBeTruthy()
    expect(screen.queryByText('bike.chain')).toBeNull()
    expect(screen.getByText('Klingel')).toBeTruthy()
  })

  it('marks a negative stored distance as an invalid total on its row', () => {
    show([component({ total_distance_m: -1500 })])
    const marked = screen.getByText(/ungültiger Gesamtwert/)
    expect(marked.textContent).toMatch(/^\u22121,5\skm · ungültiger Gesamtwert$/)
    expect(marked.className).toContain('text-amber-800')
  })

  it('asks for the price in the currency of the equipment and names none while it is unknown', async () => {
    show([], 'CHF')
    await userEvent.click(screen.getByRole('button', { name: /Hinzufügen/ }))
    expect(screen.getByPlaceholderText('Kaufpreis (CHF)')).toBeTruthy()
    cleanup()
    show([])
    await userEvent.click(screen.getByRole('button', { name: /Hinzufügen/ }))
    expect(screen.getByPlaceholderText('Kaufpreis')).toBeTruthy()
  })
})
