import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { useState } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import {
  useWorkshop,
  type WorkshopIdentityInput,
  type WorkshopRequest,
  type WorkshopRow,
  type WorkshopView,
} from '@/api/workshop'
import { i18n } from '@/i18n/i18n'
import { gearSchema } from '@/lib/generatedGearSchema'
import { createWorkshopServer, fakeRow, type WorkshopFakeServer } from '@/test/workshopFakeServer'
import { useWorkshopEditors } from './WorkshopEditors'
import { useWorkshopLinks } from './workshopLinks'
import { newUuid } from '@/lib/uuid'

const { apiClient } = vi.hoisted(() => ({ apiClient: vi.fn() }))
vi.mock('@/api/client', async original => ({ ...(await original<typeof import('@/api/client')>()), apiClient }))
vi.mock('@/providers/UserProvider', () => ({
  useCurrentUserId: () => 'owner',
  useUser: () => ({ locale: 'en', units: 'metric' }),
  useAccountCurrency: () => 'EUR',
}))
vi.mock('@/lib/auth', () => ({
  isAuthenticated: () => true,
  apiFetch: vi.fn(async () => Response.json(gearSchema, { headers: { ETag: '"catalog"' } })),
}))

let server: WorkshopFakeServer
const noted = (row: WorkshopRow, identity: Partial<WorkshopIdentityInput> = {}): WorkshopRow => ({
  ...row,
  identity: { ...row.identity!, notes: 'old note', ...identity },
})

function Page({ gear }: { gear: string }) {
  const { data } = useWorkshop({ view: 'equipment', gear, limit: 200 })
  return data ? <Editors view={data} /> : null
}
function Editors({ view }: { view: WorkshopView }) {
  const links = useWorkshopLinks(view.gear?.target.id)
  const editors = useWorkshopEditors({ view, gearRow: view.gear, rows: view.items, links })
  return (
    <>
      <p>revision {view.revision}</p>
      <button type="button" onClick={() => editors.open('edit', view.items[0])}>
        open part
      </button>
      <button type="button" onClick={() => editors.openEquipment('edit')}>
        open equipment
      </button>
      {editors.element}
    </>
  )
}
function App() {
  const [gear, setGear] = useState('bikeA')
  return (
    <>
      <button type="button" onClick={() => setGear('bikeB')}>
        other equipment
      </button>
      <Page key={gear} gear={gear} />
    </>
  )
}

const identity = (id: string) => server.rows('owner').find(row => row.target.id === id)?.identity
/** Another device saves these fields of an entry. */
async function saveElsewhere(id: string, change: Partial<WorkshopIdentityInput>, at = '2026-03-19T12:00:00Z') {
  const row = server.rows('owner').find(item => item.target.id === id)!
  const { definition: _, ...recorded } = row.identity!
  const body = {
    requestId: newUuid(),
    revision: server.revision('owner'),
    changes: [
      {
        order: 1,
        kind: 'edit',
        target: row.target,
        at,
        data: { identity: { ...recorded, ...change } },
      },
    ],
  }
  const { digest } = await server.handle<{ digest: string }>('/gear/workshop/preview', { method: 'POST', body })
  await server.handle('/gear/workshop/commit', { method: 'POST', body: { ...body, digest } })
}
const button = (name: string) => screen.findByRole('button', { name })
async function click(name: string) {
  fireEvent.click(await button(name))
}
async function confirmChange() {
  const review = within(await screen.findByRole('dialog', { name: 'Review changes' }))
  const save = await review.findByRole('button', { name: 'Apply change' })
  const shown = review.getAllByRole('row').flatMap(row => row.textContent?.match(/^(Brand|Notes).*/)?.[0] ?? [])
  await act(async () => fireEvent.click(save))
  return shown
}

beforeEach(async () => {
  await i18n.changeLanguage('en')
  const mounted = (gearId: string) => {
    const place = { state: 'mounted', free: false, active: true, reminders: true, gearId } as const
    return { today: place, at: place }
  }
  server = createWorkshopServer(
    {
      owner: {
        rows: [
          fakeRow('gear', 'bikeA', 'Bike A', 'bike'),
          noted(fakeRow('gear', 'bikeB', 'Bike B', 'bike')),
          noted(fakeRow('part', 'saddleA', 'Saddle A', 'bike.saddle', mounted('bikeA'))),
          noted(fakeRow('part', 'saddleB', 'Saddle B', 'bike.saddle', mounted('bikeB'))),
        ],
      },
    },
    () => 'owner',
  )
  apiClient.mockImplementation((path: string, options?: object) => server.handle(path, options))
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { staleTime: 300_000, retry: false } } })}
    >
      <MemoryRouter>
        <App />
      </MemoryRouter>
    </QueryClientProvider>,
  )
  await screen.findByText('revision 1')
})

describe('a draft built from older data', () => {
  it('keeps a note saved elsewhere since the parts were read', async () => {
    // The first editor reads every part; the next one opens with those rows although the page is newer.
    await click('open part')
    await screen.findByLabelText('Name')
    fireEvent.click(screen.getAllByRole('button', { name: 'Cancel' }).at(-1)!)
    await saveElsewhere('saddleB', { notes: 'new note' })
    await click('other equipment')
    await screen.findByText('revision 2')
    await click('open part')
    fireEvent.change(await screen.findByLabelText('Brand'), { target: { value: 'Mine' } })
    await click('Review changes')
    expect(await confirmChange()).toEqual(['Brand—Mine'])
    await waitFor(() => expect(server.revision('owner')).toBe('3'))
    expect(identity('saddleB')).toMatchObject({ brand: 'Mine', notes: 'new note' })
  })

  it.each([
    ['open part', 'saddleB', 'Review changes'],
    ['open equipment', 'bikeB', 'Review changes'],
  ])('keeps a note saved elsewhere while the form was open (%s)', async (open, id, submit) => {
    await click('other equipment')
    await click(open)
    fireEvent.change(await screen.findByLabelText('Brand'), { target: { value: 'Mine' } })
    await saveElsewhere(id, { notes: 'new note' })
    await click(submit)
    await click('Check again')
    expect(await confirmChange()).toEqual(['Brand—Mine'])
    await waitFor(() => expect(server.revision('owner')).toBe('3'))
    expect(identity(id)).toMatchObject({ brand: 'Mine', notes: 'new note' })
  })

  it('names the other value where both sides changed the same field', async () => {
    await click('other equipment')
    await click('open part')
    fireEvent.change(await screen.findByLabelText('Brand'), { target: { value: 'Mine' } })
    await saveElsewhere('saddleB', { brand: 'Theirs' })
    await click('Review changes')
    await click('Check again')
    expect(await confirmChange()).toEqual([
      'BrandChanged elsewhere in the meantime. Saving keeps your entry.TheirsMine',
    ])
    await waitFor(() => expect(identity('saddleB')).toMatchObject({ brand: 'Mine' }))
  })

  it('says so when the entries no longer fit and keeps them in the form', async () => {
    await click('other equipment')
    await click('open part')
    fireEvent.change(await screen.findByLabelText('Name'), { target: { value: 'Mine' } })
    server.convert('saddleB', 'owner')
    await click('Review changes')
    await click('Check again')
    const review = await screen.findByRole('dialog', { name: 'Review changes' })
    await waitFor(() => expect(review).toHaveTextContent('“Saddle B” was changed elsewhere in the meantime'))
    expect(within(review).queryByRole('button', { name: 'Check again' })).toBeNull()
    fireEvent.click(within(review).getByRole('button', { name: 'Back to editing' }))
    // The page reads the current state, the form keeps what was entered.
    await screen.findByText('revision 2')
    expect(screen.getByLabelText('Name')).toHaveValue('Mine')
    expect(server.commits()).toHaveLength(0)
  })
})

describe('a change that counts from now', () => {
  const recorded = () => Date.parse((server.commits().at(-1)!.body as WorkshopRequest).changes[0].at)
  const pause = () => new Promise(resolve => setTimeout(resolve, 20))

  it('counts from the moment it is sent, not from when the form was opened', async () => {
    await click('open part')
    fireEvent.change(await screen.findByLabelText('Brand'), { target: { value: 'Mine' } })
    await pause()
    const sent = Date.now()
    await click('Review changes')
    await confirmChange()
    await waitFor(() => expect(server.commits()).toHaveLength(1))
    expect(recorded()).toBeGreaterThanOrEqual(sent)
  })

  it('counts after what was saved elsewhere before it was checked again', async () => {
    await click('open part')
    fireEvent.change(await screen.findByLabelText('Brand'), { target: { value: 'Mine' } })
    await saveElsewhere('saddleA', { notes: 'new note' })
    await click('Review changes')
    const again = await button('Check again')
    await pause()
    const checked = Date.now()
    fireEvent.click(again)
    await confirmChange()
    await waitFor(() => expect(server.commits()).toHaveLength(2))
    expect(recorded()).toBeGreaterThanOrEqual(checked)
  })
})

describe('a change dated to an earlier time', () => {
  const sent = () => (server.commits().at(-1)!.body as WorkshopRequest).changes[0]
  function chooseDay(date: string) {
    fireEvent.change(screen.getByLabelText('Effective time'), { target: { value: 'date' } })
    fireEvent.change(screen.getByLabelText('Date'), { target: { value: date } })
  }

  it('is compared with what was recorded then, not with later changes from elsewhere', async () => {
    await click('open part')
    fireEvent.change(await screen.findByLabelText('Brand'), { target: { value: 'Mine' } })
    chooseDay('2026-02-01')
    await waitFor(() => expect(screen.getByRole('button', { name: 'Review changes' })).toBeEnabled())
    await saveElsewhere('saddleA', { notes: 'later note' })
    await click('Review changes')
    await click('Check again')
    expect(await confirmChange()).toEqual(['Brand—Mine'])
    await waitFor(() => expect(server.commits()).toHaveLength(2))
    expect(sent()).toMatchObject({ data: { identity: { brand: 'Mine', notes: 'old note' } } })
    expect(sent().at).toMatch(/^2026-0[12]/)
    expect(identity('saddleA')).toMatchObject({ notes: 'later note' })
  })

  it('takes over from elsewhere what was corrected for that time', async () => {
    await click('open part')
    fireEvent.change(await screen.findByLabelText('Brand'), { target: { value: 'Mine' } })
    chooseDay('2026-02-01')
    await waitFor(() => expect(screen.getByRole('button', { name: 'Review changes' })).toBeEnabled())
    await saveElsewhere('saddleA', { notes: 'corrected note' }, '2026-01-01T12:00:00Z')
    await click('Review changes')
    await click('Check again')
    expect(await confirmChange()).toEqual(['Brand—Mine'])
    await waitFor(() => expect(server.commits()).toHaveLength(2))
    expect(sent()).toMatchObject({ data: { identity: { brand: 'Mine', notes: 'corrected note' } } })
  })

  it('leaves the other details of equipment as they were then', async () => {
    await saveElsewhere('bikeB', { notes: 'later note', model: 'Later' })
    await click('other equipment')
    await click('open equipment')
    fireEvent.change(await screen.findByLabelText('Brand'), { target: { value: 'Mine' } })
    expect(screen.getByLabelText('Model')).toHaveValue('Later')
    chooseDay('2026-02-01')
    await click('Review changes')
    expect(await confirmChange()).toEqual(['Brand—Mine'])
    await waitFor(() => expect(server.commits()).toHaveLength(2))
    expect(sent()).toMatchObject({ data: { identity: { brand: 'Mine', notes: 'old note' } } })
    expect((sent().data as { identity: WorkshopIdentityInput }).identity.model).toBeUndefined()
    expect(identity('bikeB')).toMatchObject({ notes: 'later note', model: 'Later' })
  })
})
