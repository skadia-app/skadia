import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { CostPosting, WorkshopLocation } from '@/api/workshop'
import { gearSchema } from '@/lib/generatedGearSchema'
import { careAccount, careOperation, chainTarget, ride, waxed, waxing } from '@/test/workshopCareAccount'
import { createWorkshopServer, fakeRow, type FakeAccountSeed } from '@/test/workshopFakeServer'
import type { StartReview } from '../WorkshopConfirmation'
import { useWorkshopSelection } from '../selection'
import { useWorkshopLinks } from '../workshopLinks'
import { HistoryPanel } from './HistoryPanel'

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

const start = vi.fn<StartReview>()
const seed = careAccount()

function History({ rows }: { rows: ReturnType<ReturnType<typeof createWorkshopServer>['rows']> }) {
  const links = useWorkshopLinks()
  const selection = useWorkshopSelection('Europe/Berlin', new Date('2025-06-01'))
  return (
    <HistoryPanel
      rows={rows}
      selection={selection}
      links={links}
      zone="Europe/Berlin"
      start={start}
      onRetroactive={vi.fn()}
    />
  )
}

function show(account: FakeAccountSeed = seed) {
  const server = createWorkshopServer({ owner: account }, () => 'owner')
  apiClient.mockImplementation((path: string, options?: object) => server.handle(path, options))
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter initialEntries={['/gear?tab=history&history=operations']}>
        <History rows={server.rows()} />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

const dialog = () => within(screen.getByRole('dialog'))
async function entry(id: string) {
  const find = () => document.querySelector<HTMLElement>(`[data-operation="${id}"]`)
  await vi.waitFor(() => expect(find()).not.toBeNull())
  return within(find()!)
}
const review = () => fireEvent.click(dialog().getByRole('button', { name: 'Änderungen prüfen' }))

beforeEach(() => {
  apiClient.mockReset()
  start.mockClear()
})

describe('Corrections in the history', () => {
  it('settles the work of a cancelled task together with it', async () => {
    show()
    fireEvent.click((await entry('waxing-op')).getByRole('button', { name: 'Stornieren' }))
    expect(await dialog().findByRole('radio', { name: /^Behalten/ })).toBeChecked()
    review()
    expect(start.mock.lastCall?.[0]).toMatchObject([
      { kind: 'cancel', supersedes: 'waxing-op' },
      {
        kind: 'service',
        supersedes: 'waxed-op',
        at: waxed.at,
        data: { service: { event: { taskIds: [], description: waxing.name } } },
      },
    ])
    fireEvent.click(dialog().getByRole('radio', { name: 'Ebenfalls entfernen' }))
    await vi.waitFor(() => expect(dialog().getByRole('button', { name: 'Änderungen prüfen' })).toBeEnabled())
    review()
    expect(start.mock.lastCall?.[0]).toMatchObject([
      { kind: 'cancel', supersedes: 'waxing-op' },
      { kind: 'cancel', supersedes: 'waxed-op' },
    ])
  })

  it('corrects the amount of a booking and keeps the activity it was recorded at', async () => {
    const anchor = { activityId: ride.activityId, boundary: 'end' as const }
    const posting: CostPosting = {
      id: 'wax',
      kind: 'service',
      state: 'booked',
      target: chainTarget,
      storage: true,
      amount: '12',
      currency: 'EUR',
      at: waxed.at,
      serviceId: waxed.id,
    }
    const { operations = [], costs } = seed.records!
    show({
      ...seed,
      records: {
        ...seed.records,
        operations: [
          ...operations,
          careOperation('wax-op', { kind: 'cost', at: waxed.at, sequence: 4, data: { anchor, cost: { posting } } }),
        ],
        costs: {
          ...costs!,
          postings: [posting],
          operations: { wax: 'wax-op' },
          anchors: { wax: { ...anchor, drifted: false } },
        },
      },
    })
    fireEvent.click((await entry('wax-op')).getByRole('button', { name: 'Korrigieren' }))
    fireEvent.change(await dialog().findByRole('textbox', { name: /^Betrag/ }), { target: { value: '14,50' } })
    review()
    expect(start.mock.lastCall?.[0]).toMatchObject([
      {
        kind: 'cost',
        supersedes: 'wax-op',
        at: waxed.at,
        data: { anchor, cost: { posting: { amount: '14.5', currency: 'EUR', serviceId: waxed.id } } },
      },
    ])
  })

  /** A bike with both wheels and a chain that were mounted together. */
  function mountedTogether(): FakeAccountSeed {
    const row = (
      kind: 'gear' | 'part',
      id: string,
      name: string,
      typeKey: string,
      place: Partial<WorkshopLocation>,
    ) => {
      const at = { state: 'mounted', free: false, active: true, reminders: true, ...place } as WorkshopLocation
      const base = fakeRow(kind, id, name, typeKey, { at, today: at })
      const template = gearSchema.templates?.find(item => item.key === typeKey)
      return { ...base, identity: { ...base.identity!, definition: { target: base.target, typeKey, template } } }
    }
    const on = (slot: string) => ({ gearId: 'bike', slot })
    return {
      rows: [
        row('gear', 'bike', 'Tourenrad', 'bike', { state: 'active' }),
        row('gear', 'other', 'Stadtrad', 'bike', { state: 'active' }),
        row('part', 'front', 'Vorderrad', 'bike.wheel', on('wheel_front')),
        row('part', 'rear', 'Hinterrad', 'bike.wheel', on('wheel_rear')),
        row('part', 'chain', 'Kette', 'bike.chain', on('chain')),
      ],
      records: {
        operations: [
          careOperation('mounting', {
            kind: 'move',
            target: { kind: 'part', id: 'front' },
            data: {
              moves: [
                { partId: 'front', ...on('wheel_front') },
                { partId: 'rear', ...on('wheel_rear') },
                { partId: 'chain', ...on('chain') },
              ],
            },
          }),
        ],
      },
    }
  }
  it('says how many parts a mounting concerns, and once that they stay', async () => {
    show(mountedTogether())
    const listed = await entry('mounting')
    fireEvent.click(listed.getByRole('button', { name: 'Stornieren' }))
    expect(dialog().getByText('und 2 weitere Teile')).toBeInTheDocument()
    expect(dialog().getAllByText(/in deinem Bestand/)).toHaveLength(1)
    expect(dialog().getByText(/^Alle 3 Teile bleiben in deinem Bestand/)).toBeInTheDocument()
  })

  it('corrects a recorded opening balance in the units of the account', async () => {
    const opening = careOperation('opened', {
      kind: 'opening',
      data: { balances: { distance_m: 500_000, activity_count: 12 }, estimated: true },
    })
    show({ ...seed, records: { operations: [opening] } })
    const listed = await entry('opened')
    expect(listed.getByText('500,0 km')).toBeVisible()
    expect(listed.getByText('Die Werte sind geschätzt')).toBeVisible()
    fireEvent.click(listed.getByRole('button', { name: 'Korrigieren' }))
    const distance = dialog().getByRole('textbox', { name: 'Distanz (km)' })
    expect(distance).toHaveValue('500')
    const button = dialog().getByRole('button', { name: 'Änderungen prüfen' })
    await vi.waitFor(() => expect(button).toBeEnabled())
    fireEvent.change(distance, { target: { value: '' } })
    expect(button).toBeDisabled()
    expect(button).toHaveAccessibleDescription(/^Anfangsstände müssen mindestens null betragen/)
    fireEvent.change(distance, { target: { value: '620,5' } })
    fireEvent.click(dialog().getByRole('checkbox', { name: 'Die Werte sind geschätzt' }))
    review()
    expect(start.mock.lastCall?.[0]).toMatchObject([
      {
        kind: 'opening',
        supersedes: 'opened',
        data: { balances: { distance_m: 620_500, activity_count: 12 }, estimated: false },
      },
    ])
  })

  it('keeps an opening balance above the share recorded for a mounting', async () => {
    const part = { target: chainTarget, at: '2025-04-01T00:00:00Z' }
    const opening = careOperation('opened', { ...part, kind: 'opening', data: { balances: { distance_m: 1_000_000 } } })
    const share = careOperation('part-of-it', {
      ...part,
      kind: 'share',
      order: 2,
      data: { since: '2025-03-01T00:00:00Z', balances: { distance_m: 800_000 } },
    })
    show({ ...seed, records: { operations: [opening, share] } })
    fireEvent.click((await entry('opened')).getByRole('button', { name: 'Korrigieren' }))
    const button = dialog().getByRole('button', { name: 'Änderungen prüfen' })
    const distances = () => dialog().getAllByRole('textbox', { name: 'Distanz (km)' })
    await vi.waitFor(() => expect(button).toBeEnabled())
    fireEvent.change(distances()[0], { target: { value: '800' } })
    expect(button).toBeEnabled()
    fireEvent.change(distances()[0], { target: { value: '500' } })
    expect(button).toBeDisabled()
    expect(button).toHaveAccessibleDescription(
      /^Seit .*2025.* sind davon 800\skm vermerkt, mehr als dieser Anfangsstand\..*„Bisherige Nutzung“/,
    )
    const together = dialog().getByRole('combobox', { name: 'Entscheidung zu diesem Vorgang' })
    fireEvent.change(together, { target: { value: 'correct' } })
    fireEvent.change(distances()[1], { target: { value: '400' } })
    expect(button).toBeEnabled()
    fireEvent.change(together, { target: { value: 'cancel' } })
    expect(button).toBeEnabled()
    review()
    expect(start.mock.lastCall?.[0]).toMatchObject([
      { kind: 'opening', supersedes: 'opened', data: { balances: { distance_m: 500_000 } } },
      { kind: 'cancel', supersedes: 'part-of-it' },
    ])
  })

  it('lowers an opening balance to the largest of the shares that its field shows alike', async () => {
    const part = { target: chainTarget, at: '2025-04-01T00:00:00Z' }
    const opening = careOperation('opened', { ...part, kind: 'opening', data: { balances: { distance_m: 1_000_000 } } })
    const shares = [749_999.8, 750_000].map((distance_m, i) =>
      careOperation(`share-${i}`, {
        ...part,
        kind: 'share',
        order: 2 + i,
        data: { since: `2025-0${2 + i}-01T00:00:00Z`, balances: { distance_m } },
      }),
    )
    show({ ...seed, records: { operations: [opening, ...shares] } })
    fireEvent.click((await entry('opened')).getByRole('button', { name: 'Korrigieren' }))
    const button = dialog().getByRole('button', { name: 'Änderungen prüfen' })
    await vi.waitFor(() => expect(button).toBeEnabled())
    fireEvent.change(dialog().getAllByRole('textbox', { name: 'Distanz (km)' })[0], { target: { value: '750' } })
    expect(button).toBeEnabled()
    review()
    expect(start.mock.lastCall?.[0]).toMatchObject([
      { kind: 'opening', supersedes: 'opened', data: { balances: { distance_m: 750_000 } } },
    ])
  })

  it('keeps a corrected share within its opening balance', async () => {
    const part = { target: chainTarget, at: '2025-04-01T00:00:00Z' }
    const opening = careOperation('opened', { ...part, kind: 'opening', data: { balances: { distance_m: 1_000_000 } } })
    const share = careOperation('part-of-it', {
      ...part,
      kind: 'share',
      order: 2,
      data: { since: '2025-03-01T00:00:00Z', balances: { distance_m: 800_000 } },
    })
    show({ ...seed, records: { operations: [opening, share] } })
    fireEvent.click((await entry('part-of-it')).getByRole('button', { name: 'Korrigieren' }))
    const button = dialog().getByRole('button', { name: 'Änderungen prüfen' })
    await vi.waitFor(() => expect(button).toBeEnabled())
    fireEvent.change(dialog().getByRole('textbox', { name: 'Distanz (km)' }), { target: { value: '1001' } })
    expect(button).toHaveAccessibleDescription('Der Anteil muss zwischen null und dem Anfangsstand liegen.')
  })
})
