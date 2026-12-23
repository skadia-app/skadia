import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { activateBikeSetup, listBikeSetups, updateBikeSetup } from '@/api/gear'
import type { BikeSetup } from '@/api/types'
import { i18n } from '@/i18n/i18n'
import BikeSetupsSection from './BikeSetupsSection'

vi.mock('@/api/gear', () => ({
  listBikeSetups: vi.fn(),
  createBikeSetup: vi.fn(),
  updateBikeSetup: vi.fn(),
  deleteBikeSetup: vi.fn(),
  activateBikeSetup: vi.fn(() => Promise.resolve({})),
}))
vi.mock('@/lib/gearSchema', async importOriginal => {
  const { gearSchema } = await import('@/lib/generatedGearSchema')
  return { ...(await importOriginal<typeof import('@/lib/gearSchema')>()), useGearSchema: () => gearSchema }
})
vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'de', units: 'metric' }) }))

const setup = (id: string, name: string, active: boolean) =>
  ({ id, gear_id: 'bike', name, is_active: active, created_at: '', updated_at: '' }) as BikeSetup
const part = (id: string, name: string, status: string) => ({
  id,
  name,
  status,
  type: 'chain',
  type_key: 'bike.chain',
})
const summer = setup('summer', 'Sommer', true)
const winter: BikeSetup = {
  ...setup('winter', 'Winter', false),
  component_snapshot: {
    version: 1,
    captured_at: '2025-01-01T00:00:00Z',
    components: [
      { ...part('a', 'Kette A', 'active'), brand: 'Muster' },
      part('b', 'Kette B', 'active'),
      part('c', 'Kette C', 'stored'),
      { ...part('d', 'Kette D', 'active'), removed_at: '2024-12-01T00:00:00Z' },
    ],
  },
}

function renderSetups(setups: BikeSetup[]) {
  vi.mocked(listBikeSetups).mockResolvedValue(setups)
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <BikeSetupsSection gearId="bike" />
    </QueryClientProvider>,
  )
}

beforeEach(async () => {
  vi.clearAllMocks()
  await i18n.changeLanguage('de')
})

describe('BikeSetupsSection', () => {
  it('counts the parts mounted when a setup was saved and names their type', async () => {
    renderSetups([summer, winter])
    await userEvent.selectOptions(await screen.findByRole('combobox', { name: 'Setup auswählen' }), 'winter')
    const parts = screen.getByText('Beim Speichern montiert · 2 Teile').closest('details')!
    expect(within(parts).getAllByRole('listitem', { hidden: true })).toHaveLength(2)
    expect(within(parts).getByText('Kette · Muster')).toBeInTheDocument()
    expect(within(parts).queryByText('Kette C')).toBeNull()
  })

  it('explains beside the button that activating leaves the mounted parts alone', async () => {
    renderSetups([summer, winter])
    const choice = await screen.findByRole('combobox', { name: 'Setup auswählen' })
    expect(screen.queryByRole('button', { name: 'Aktivieren' })).toBeNull()
    await userEvent.selectOptions(choice, 'winter')
    const activate = screen.getByRole('button', { name: 'Aktivieren' })
    expect(activate).toHaveAccessibleDescription(/montierten Teile bleiben, wie sie sind/)
    await userEvent.click(activate)
    expect(vi.mocked(activateBikeSetup).mock.calls[0][0]).toBe('winter')
  })

  it('says why a setup cannot be deleted', async () => {
    renderSetups([summer, winter])
    const remove = await screen.findByRole('button', { name: 'Löschen' })
    expect(remove).toBeDisabled()
    expect(remove).toHaveAccessibleDescription('Aktive Setups können nicht gelöscht werden.')
    await userEvent.selectOptions(screen.getByRole('combobox', { name: 'Setup auswählen' }), 'winter')
    expect(screen.getByRole('button', { name: 'Löschen' })).toBeEnabled()
  })

  it('keeps decimals entered with a comma and shows them the same way', async () => {
    renderSetups([{ ...summer, tires: { front_width_in: 2.4 }, suspension_rear: { sag_pct: '25 bis 30' } }])
    await userEvent.click(await screen.findByRole('button', { name: 'Bearbeiten' }))
    await userEvent.type(screen.getByRole('textbox', { name: 'Fahrergewicht (kg)' }), '72,5')
    await userEvent.click(screen.getByRole('button', { name: 'Reifen' }))
    expect(screen.getByRole('textbox', { name: /^Vorne: Breite/ })).toHaveValue('2,4')
    await userEvent.type(screen.getByRole('textbox', { name: /^Vorne: Druck/ }), '1,75')
    await userEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    expect(vi.mocked(updateBikeSetup).mock.calls[0][1]).toMatchObject({
      rider_weight_kg: 72.5,
      tires: { front_width_in: 2.4, front_pressure_bar: 1.75 },
      suspension_rear: { sag_pct: '25 bis 30' },
    })
  })
})
