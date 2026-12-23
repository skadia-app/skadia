import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { RotationView, WorkshopRow } from '@/api/workshop'
import { bikeTarget, careAccount, chainTarget, ride, waxed, waxing } from '@/test/workshopCareAccount'
import { detailHead, detailProps } from '@/test/workshopDetailFixtures'
import { createWorkshopServer, fakeRow } from '@/test/workshopFakeServer'
import { EquipmentCare } from './EquipmentCare'

const { apiClient } = vi.hoisted(() => ({ apiClient: vi.fn() }))
vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient,
}))
vi.mock('@/lib/auth', () => ({ isAuthenticated: () => false, apiFetch: vi.fn() }))
vi.mock('@/providers/UserProvider', () => ({
  useCurrentUserId: () => 'owner',
  useUser: () => ({ locale: 'de', units: 'metric' }),
  useAccountCurrency: () => 'EUR',
}))
vi.mock('../../useDocuments', async importOriginal => ({
  ...(await importOriginal<typeof import('../../useDocuments')>()),
  useGearDocuments: () => ({ data: [] }),
}))

const chains: RotationView = {
  id: 'group',
  gearId: bikeTarget.id,
  name: 'Winterketten',
  position: 'drive',
  memberIds: ['spare'],
  interval: { metric: 'distance_m', limit: 500_000 },
  order: ['spare'],
  rows: [
    {
      partId: 'spare',
      state: 'stored',
      availability: { state: 'stored', active: false, free: true, reminders: false },
      lifetime: {},
      measurementKey: 'chain_elongation',
      candidate: { selectable: true },
    },
  ],
  nextPartId: 'spare',
  partType: 'bike.chain',
  nextAction: 'replace',
  canEnrollOccupant: false,
  paused: false,
}

interface Setup {
  search?: string
  historical?: boolean
  range?: { from: string; through: string }
}

function setup({ search = '', historical = false, range = undefined }: Setup = {}) {
  const spare: WorkshopRow = fakeRow('part', 'spare', 'Ersatzkette', 'bike.chain')
  const seed = careAccount()
  const server = createWorkshopServer({ owner: { ...seed, rows: [...seed.rows!, spare] } }, () => 'owner')
  apiClient.mockImplementation((path: string, options?: object) => server.handle(path, options))
  const props = detailProps()
  const [gear, chain] = server.rows()
  props.links.search = new URLSearchParams(search)
  props.selection = { ...props.selection, historical, range: range ?? {} }
  props.head = { ...detailHead, zone: 'Europe/Berlin', gear, rotations: [chains] }
  props.rows = [chain, spare]
  props.editors.inventory = server.rows()
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <EquipmentCare {...props} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return props
}

const button = (name: string | RegExp) => screen.getByRole('button', { name })
const dialog = () => within(screen.getByRole('dialog'))

beforeEach(() => {
  apiClient.mockReset()
})

describe('EquipmentCare', () => {
  it('follows the tab and filter in the address and leaves for the parts it names', async () => {
    const props = setup({ search: 'careFilter=due' })
    fireEvent.click(await screen.findByRole('button', { name: 'Alle Aufgaben anzeigen' }))
    expect(props.links.edit).toHaveBeenLastCalledWith({ careFilter: null, focus: null }, true)
    fireEvent.click(button('Kettenrotation'))
    expect(props.links.edit).toHaveBeenLastCalledWith({ care: 'rotation', focus: null })
  })

  it('opens a part of the plan among the components', async () => {
    const props = setup()
    fireEvent.click((await screen.findAllByRole('button', { name: 'Kette' }))[0])
    expect(props.links.edit).toHaveBeenLastCalledWith({
      tab: 'components',
      component: chainTarget.id,
      care: null,
      focus: null,
    })
  })

  it('lists the log of the selected period', async () => {
    setup({ search: 'care=log', range: { from: '2025-01-01', through: '2025-12-31' } })
    expect(await screen.findByText(waxed.notes!)).toBeInTheDocument()
  })

  it('leaves out of the log what was recorded outside the selected period', async () => {
    setup({ search: 'care=log', range: { from: '2026-01-01', through: '2026-12-31' } })
    await vi.waitFor(() => expect(screen.queryByRole('status')).toBeNull())
    expect(screen.queryByText(waxed.notes!)).toBeNull()
  })

  it('places new work after an activity and closes the editor once it is saved', async () => {
    const props = setup()
    fireEvent.click(await screen.findByRole('button', { name: `Erledigung erfassen: ${waxing.name}` }))
    const time = dialog().getByLabelText('Zeitpunkt')
    await vi.waitFor(() => expect(time.querySelector('option[value="after"]')).not.toBeNull())
    fireEvent.change(time, { target: { value: 'after' } })
    fireEvent.change(dialog().getByLabelText('Aktivität'), { target: { value: ride.activityId } })
    fireEvent.click(button('Änderungen prüfen'))
    const [changes, committed] = props.editors.start.mock.lastCall!
    expect(changes).toMatchObject([
      { target: chainTarget, at: ride.endedAt, data: { anchor: { activityId: ride.activityId, boundary: 'end' } } },
    ])
    act(committed)
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('names the chains of the rotation from the inventory and opens parts and readings from it', () => {
    const props = setup({ search: 'care=rotation&focus=group' })
    fireEvent.click(button('Ersatzkette'))
    expect(props.links.edit).toHaveBeenLastCalledWith({
      tab: 'components',
      component: 'spare',
      care: null,
      focus: null,
    })
    fireEvent.click(button('Lagerteil anlegen'))
    expect(props.editors.openNewPart).toHaveBeenCalledWith('bike.chain', 'drive')
    fireEvent.click(button(/^Längung.*Ersatzkette/))
    expect(dialog().getByLabelText('Messgröße')).toHaveValue('Längung')
  })

  it('shows the rotation read-only in a past snapshot', () => {
    setup({ search: 'care=rotation', historical: true })
    expect(button('Ersatzkette')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /^Längung/ })).toBeNull()
  })
})
