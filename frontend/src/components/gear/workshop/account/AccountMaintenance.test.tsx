import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { Notice, ServiceSeries } from '@/api/workshop'
import {
  bikeTarget,
  careAccount,
  careOperation,
  chainTarget,
  ride,
  taskStart,
  waxed,
  waxing,
} from '@/test/workshopCareAccount'
import { detailHead, detailProps } from '@/test/workshopDetailFixtures'
import { createWorkshopServer, type FakeAccountSeed } from '@/test/workshopFakeServer'
import { AccountMaintenance } from './AccountMaintenance'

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

const seed = careAccount()

// The recorded entries are older than the default period.
const june = { from: '2025-06-01', through: '2025-06-30' }

function setup(search = '', account: FakeAccountSeed = seed, range: { from?: string; through?: string } = june) {
  const server = createWorkshopServer({ owner: account }, () => 'owner')
  apiClient.mockImplementation((path: string, options?: object) => server.handle(path, options))
  const props = detailProps()
  props.links.search = new URLSearchParams(search)
  props.selection = { ...props.selection, range }
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <AccountMaintenance
          head={{ ...detailHead, zone: 'Europe/Berlin' }}
          rows={server.rows()}
          selection={props.selection}
          links={props.links}
          editors={props.editors}
        />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  return { props, server }
}

const length: ServiceSeries = {
  id: 'length',
  operationId: 'length-op',
  key: 'chain_elongation',
  name: 'Kettenlängung',
  unit: '%',
  direction: 'increasing',
  limit: 0.5,
  target: chainTarget,
}
const withReading: FakeAccountSeed = {
  rows: seed.rows!.map(row => (row.target.id === 'chain' ? { ...row, care: { ...row.care!, series: [length] } } : row)),
  records: {
    ...seed.records,
    operations: [
      ...seed.records!.operations!,
      careOperation('length-op', { data: { service: { series: length } } }),
      careOperation('reading-op', {
        at: '2025-05-12T08:00:00Z',
        data: { service: { point: { seriesId: 'length', value: 0.125 } } },
      }),
    ],
    points: [
      {
        id: 'reading',
        operationId: 'reading-op',
        seriesId: 'length',
        target: chainTarget,
        at: '2025-05-12T08:00:00Z',
        order: 1,
        value: 0.125,
      },
    ],
  },
}

const button = (name: string | RegExp) => screen.getByRole('button', { name })
const dialog = () => within(screen.getByRole('dialog'))
const reads = () => apiClient.mock.calls.map(([path]) => new URL(path, 'http://test').searchParams)

beforeEach(() => {
  apiClient.mockReset()
})

describe('AccountMaintenance', () => {
  const rotation: Notice = {
    id: 'ring',
    kind: 'rotation',
    name: 'Kettenwechsel',
    target: bikeTarget,
    gearId: 'bike',
    state: 'due',
  }

  it('lists notices across the account with the filter from the address and follows them', async () => {
    const { props } = setup('careFilter=due', { ...seed, records: { ...seed.records, notices: [rotation] } })
    fireEvent.click(await screen.findByRole('button', { name: 'Kettenwechsel' }))
    expect(props.links.openNotice).toHaveBeenCalledWith(rotation)
    expect(reads().some(query => query.get('section') === 'notices' && query.get('maintenance') === 'due')).toBe(true)
    // The rotation belongs to the page of its equipment.
    expect(screen.queryByRole('button', { name: 'Kettenrotation' })).toBeNull()
  })

  it('opens parts in the stock and equipment on its own page', async () => {
    const bikeTask = { ...waxing, id: 'brakes', operationId: 'brakes-op', name: 'Bremsen prüfen', target: bikeTarget }
    const rows = seed.rows!.map(row =>
      row.target.id === 'bike' ? { ...row, care: { ...seed.rows![1].care!, definitions: [bikeTask] } } : row,
    )
    const { props } = setup('', { ...seed, rows })
    fireEvent.click((await screen.findAllByRole('button', { name: 'Kette' }))[0])
    expect(props.links.edit).toHaveBeenCalledWith({
      tab: 'inventory',
      component: 'chain',
      care: null,
      focus: null,
      careFilter: null,
    })
    fireEvent.click(button('Tourenrad'))
    expect(props.links.url).toHaveBeenCalledWith('bike')
    expect(props.links.navigate).toHaveBeenCalled()
  })

  it('offers the activities of the equipment as the time of new work', async () => {
    const { props } = setup()
    fireEvent.click(await screen.findByRole('button', { name: `Erledigung erfassen: ${waxing.name}` }))
    fireEvent.change(await waitForMode('after'), { target: { value: 'after' } })
    fireEvent.change(dialog().getByLabelText('Aktivität'), { target: { value: ride.activityId } })
    fireEvent.click(button('Änderungen prüfen'))
    const [changes, committed] = props.editors.start.mock.lastCall!
    expect(changes).toMatchObject([
      {
        target: chainTarget,
        at: ride.endedAt,
        data: {
          service: { event: { taskIds: [waxing.id] } },
          anchor: { activityId: ride.activityId, boundary: 'end' },
        },
      },
    ])
    act(committed)
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('shows the earlier usage confirmed for a task and corrects it instead of confirming it twice', async () => {
    const { props } = setup()
    fireEvent.click(await screen.findByRole('button', { name: 'Bearbeiten' }))
    fireEvent.click(await dialog().findByText('Anteil am Anfangsstand bestätigen'))
    expect(dialog().getByLabelText('Distanz in km')).toHaveValue('35')
    fireEvent.click(button('Änderungen prüfen'))
    expect(props.editors.start.mock.lastCall![0]).toHaveLength(1)
    fireEvent.change(dialog().getByLabelText('Distanz in km'), { target: { value: '40' } })
    fireEvent.click(button('Änderungen prüfen'))
    expect(props.editors.start.mock.lastCall![0]).toMatchObject([
      { kind: 'service', supersedes: waxing.operationId },
      { kind: 'share', supersedes: 'share-op', data: { since: taskStart, balances: { distance_m: 40_000 } } },
    ])
  })

  it('keeps the activity of an entry when only its note changes', async () => {
    const { props } = setup('care=log', seed, {})
    fireEvent.click(await screen.findByRole('button', { name: 'Bearbeiten' }))
    fireEvent.change(await dialog().findByLabelText('Notizen'), { target: { value: 'Heißwachs, zweite Lage' } })
    fireEvent.click(button('Änderungen prüfen'))
    expect(props.editors.start.mock.lastCall![0]).toMatchObject([
      {
        supersedes: waxed.operationId,
        at: waxed.at,
        data: { anchor: { activityId: ride.activityId, boundary: 'end' } },
      },
    ])
  })

  it('keeps recorded work when its task is deleted, whatever period and tab are open', async () => {
    const { props } = setup()
    fireEvent.click(await screen.findByRole('button', { name: 'Löschen' }))
    expect(await dialog().findByRole('radio', { name: /^Behalten/ })).toBeChecked()
    expect(dialog().getByText('1 erledigte Arbeit hängt davon ab.')).toBeInTheDocument()
    fireEvent.click(button('Änderungen prüfen'))
    expect(props.editors.start.mock.lastCall![0]).toMatchObject([
      { kind: 'cancel', supersedes: waxing.operationId },
      {
        kind: 'service',
        supersedes: waxed.operationId,
        at: waxed.at,
        data: {
          service: { event: { taskIds: [], description: waxing.name, notes: waxed.notes } },
          anchor: { activityId: ride.activityId, boundary: 'end' },
        },
      },
    ])
  })

  it('removes recorded work with its task on request and asks about its booking', async () => {
    const posting = {
      id: 'wax',
      kind: 'service' as const,
      state: 'booked' as const,
      target: chainTarget,
      storage: true,
      amount: '12',
      currency: 'EUR',
      at: waxed.at,
      serviceId: waxed.id,
    }
    const costs = { ...seed.records!.costs!, postings: [posting], operations: { wax: 'wax-op' } }
    const { props } = setup('', { ...seed, records: { ...seed.records, costs } })
    fireEvent.click(await screen.findByRole('button', { name: 'Löschen' }))
    fireEvent.click(await dialog().findByRole('radio', { name: 'Ebenfalls entfernen' }))
    fireEvent.change(await dialog().findByRole('combobox', { name: /12,00/ }), { target: { value: 'reverse' } })
    fireEvent.click(button('Änderungen prüfen'))
    expect(props.editors.start.mock.lastCall![0]).toMatchObject([
      { kind: 'cancel', supersedes: waxing.operationId },
      { kind: 'cancel', supersedes: waxed.operationId },
      { kind: 'cost', data: { cost: { decision: { postingId: 'wax', action: 'reverse' } } } },
    ])
  })

  it('turns the readings of a deleted series into log entries, whatever period is open', async () => {
    const { props } = setup('care=measurements', withReading)
    fireEvent.click(await screen.findByRole('button', { name: /^Löschen/ }))
    expect(await dialog().findByText('1 Messwert hängt davon ab.')).toBeInTheDocument()
    fireEvent.click(button('Änderungen prüfen'))
    expect(props.editors.start.mock.lastCall![0]).toMatchObject([
      { kind: 'cancel', supersedes: 'length-op' },
      { kind: 'cancel', supersedes: 'reading-op' },
      {
        kind: 'service',
        target: chainTarget,
        at: '2025-05-12T08:00:00Z',
        data: { service: { event: { description: 'Kettenlängung: 0,125 %' } } },
      },
    ])
  })
})

/** The time field offers the start and end of activities once these are loaded. */
async function waitForMode(value: string) {
  const field = await dialog().findByLabelText('Zeitpunkt')
  await vi.waitFor(() => expect(field.querySelector(`option[value="${value}"]`)).not.toBeNull())
  return field
}
