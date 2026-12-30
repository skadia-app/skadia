import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import i18n from 'i18next'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import type { WorkshopPreview } from '@/api/workshop'
import { resetAuthSession } from '@/lib/authSession'
import { ChangePreview } from './ChangePreview'
import { createWorkshopRequest } from './changeRequest'
import { ContradictedEntry } from './ContradictedEntry'

const { apiClient, owner } = vi.hoisted(() => ({ apiClient: vi.fn(), owner: vi.fn(() => 'owner') }))
vi.mock('@/api/client', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/client')>()),
  apiClient,
}))
vi.mock('@/providers/UserProvider', () => ({
  useCurrentUserId: owner,
  useUser: () => ({ locale: 'de', units: 'metric' }),
}))

const target = { kind: 'part', id: 'chain' }
const changes = [{ kind: 'status', at: '2026-04-01T07:30:29Z', target, data: { state: 'stored' } }]
const preview: WorkshopPreview = {
  revision: '1',
  digest: 'first-digest',
  operations: [
    {
      ...changes[0],
      id: 'new-id',
      requestId: 'batch',
      sequence: 14,
      version: 1,
      source: 'manual',
      order: 14,
    },
  ],
  impact: null,
  issues: null,
}

async function setup(
  refreshRequest?: React.ComponentProps<typeof ChangePreview>['refreshRequest'] | null,
  direct = false,
  targetLabel: React.ComponentProps<typeof ChangePreview>['targetLabel'] = () => 'Kette Nr. 12',
) {
  const request = createWorkshopRequest('1', changes)
  const onBack = vi.fn()
  const onCommitted = vi.fn()
  const client = new QueryClient()
  render(
    <QueryClientProvider client={client}>
      <ChangePreview
        request={request}
        zone="Europe/Berlin"
        direct={direct}
        onBack={onBack}
        onCommitted={onCommitted}
        refreshRequest={
          refreshRequest === null
            ? undefined
            : (refreshRequest ?? (() => Promise.resolve({ ...request, revision: '2' })))
        }
        targetLabel={targetLabel}
      />
    </QueryClientProvider>,
    { wrapper: MemoryRouter },
  )
  await screen.findByRole('button', { name: 'Änderung übernehmen' })
  return { request, onBack, onCommitted, client }
}

const confirm = () => fireEvent.click(screen.getByRole('button', { name: 'Änderung übernehmen' }))

beforeEach(async () => {
  await i18n.changeLanguage('de')
})

afterEach(async () => {
  owner.mockReturnValue('owner')
  apiClient.mockReset()
  await act(async () => {
    await i18n.changeLanguage('en')
  })
})

describe('Workshop change confirmation', () => {
  it('promises a return to editing only where a form is open', async () => {
    apiClient.mockResolvedValueOnce(preview)
    const { onBack } = await setup(undefined, true)
    expect(screen.queryByRole('button', { name: 'Zurück zur Bearbeitung' })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Abbrechen' }))
    expect(onBack).toHaveBeenCalled()
  })

  it('keeps blocking dependencies visible and lets the editor retain the draft', async () => {
    apiClient.mockResolvedValueOnce({
      ...preview,
      issues: [
        { key: 'rule1', code: 'conversionRule', severity: 'blocking', target, parameters: { name: 'Touren zuordnen' } },
      ],
    })
    const { onBack } = await setup()
    expect(screen.getByText('Touren zuordnen')).toBeTruthy()
    expect(screen.getByText('Ändere oder entferne den Ausrüstungsbezug in der Regel.')).toBeTruthy()
    expect(screen.getByText(/09:30:29/)).toBeTruthy()
    expect(screen.queryByText(/Reihenfolge/)).toBeNull()
    expect(screen.getByRole('button', { name: 'Änderung übernehmen' })).toHaveProperty('disabled', true)
    fireEvent.click(screen.getByRole('button', { name: 'Zurück zur Bearbeitung' }))
    expect(onBack).toHaveBeenCalledOnce()
    expect(apiClient).toHaveBeenCalledTimes(1)
  })

  it('compares both records of a merge and names the one that stays', async () => {
    const counter = (value: number) => ({ value, minimum: value, certainty: 'exact' })
    const side = (id: string, number: number, distance: number) => ({
      target: { kind: 'part', id },
      number,
      name: 'Kette',
      typeKey: 'bike.chain',
      totals: { distance_m: counter(distance) },
    })
    const impact = (id: string) => ({ target: { kind: 'part', id }, activities: [], before: {}, after: {} })
    apiClient.mockResolvedValueOnce({
      ...preview,
      operations: [{ ...preview.operations![0], kind: 'merge', data: { primaryId: 'kept' } }],
      impact: [impact('chain'), impact('kept')],
      merge: {
        source: side('chain', 3, 40_000),
        primary: side('kept', 7, 100_000),
        result: { totals: { distance_m: counter(140_000) } },
        sharedActivities: 0,
        moved: { maintenance: 2 },
        keepsAlias: true,
      },
    })
    const request = createWorkshopRequest('1', changes)
    render(
      <QueryClientProvider client={new QueryClient()}>
        <ChangePreview
          request={request}
          zone="Europe/Berlin"
          onBack={vi.fn()}
          onCommitted={vi.fn()}
          refreshRequest={() => Promise.resolve(request)}
        />
      </QueryClientProvider>,
    )
    const title = '„Kette #3“ mit „Kette #7“ zusammenführen'
    expect(await screen.findByRole('dialog', { name: title })).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Zusammenführen' })).toHaveProperty('disabled', false)
    expect(screen.getByRole('columnheader', { name: /^Kette #7\s*bleibt$/ })).toBeTruthy()
    expect(screen.getByRole('row', { name: 'Distanz 40,0 km 100,0 km 140,0 km' })).toBeTruthy()
    expect(screen.getByText(/„Kette #7“ übernimmt: 2 Wartungseinträge/)).toBeTruthy()
    expect(screen.getByText(/„Kette #3“ bleibt als stillgelegter Eintrag/)).toBeTruthy()
    expect(screen.queryByRole('heading', { name: 'Änderungen der Nutzung' })).toBeNull()
  })

  it('requires a new review after a stale commit and uses the refreshed digest', async () => {
    apiClient
      .mockResolvedValueOnce(preview)
      .mockRejectedValueOnce(new ApiError(409, 'changed'))
      .mockResolvedValueOnce({ ...preview, revision: '2', digest: 'second-digest' })
      .mockResolvedValueOnce({ revision: '3', operationIds: ['new-id'] })
    const { request, onCommitted } = await setup()
    confirm()
    fireEvent.click(await screen.findByRole('button', { name: 'Erneut prüfen' }))
    await screen.findByRole('button', { name: 'Änderung übernehmen' })
    expect(apiClient).toHaveBeenCalledTimes(3)
    expect(onCommitted).not.toHaveBeenCalled()
    confirm()
    await waitFor(() => expect(onCommitted).toHaveBeenCalledOnce())
    expect(apiClient).toHaveBeenNthCalledWith(
      4,
      '/gear/workshop/commit',
      expect.objectContaining({
        body: { ...request, revision: '2', digest: 'second-digest' },
      }),
    )
  })

  it('leads a refused batch that must not be sent again back to its editor', async () => {
    apiClient.mockResolvedValueOnce(preview).mockRejectedValueOnce(new ApiError(409, 'changed'))
    const { onBack, client } = await setup(null)
    const invalidate = vi.spyOn(client, 'invalidateQueries')
    confirm()
    expect(await screen.findByRole('alert')).toHaveTextContent('Geh zurück')
    expect(screen.queryByRole('button', { name: 'Vorschau aktualisieren' })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Zurück zur Bearbeitung' }))
    expect(invalidate).toHaveBeenCalledOnce()
    expect(onBack).toHaveBeenCalledOnce()
  })

  it('takes the reason back to the editor when the change cannot be recorded as entered', async () => {
    const issue = { key: 'a', code: 'notMounted', target, severity: 'blocking', scope: 'change' as const }
    const notice = { ...issue, key: 'b', code: 'optionalSlot', severity: 'warning' }
    apiClient.mockResolvedValueOnce({ ...preview, issues: [notice, issue] })
    const blocked = await setup()
    fireEvent.click(screen.getByRole('button', { name: 'Zurück zur Bearbeitung' }))
    expect(blocked.onBack).toHaveBeenCalledWith({ issues: [issue] })
    cleanup()

    const refused = new ApiError(422, 'invalid', { code: 'workshop_invalid', details: { reason: 'history' } })
    apiClient.mockResolvedValueOnce(preview).mockRejectedValueOnce(refused)
    const { onBack } = await setup()
    confirm()
    await screen.findByRole('alert')
    fireEvent.click(screen.getByRole('button', { name: 'Zurück zur Bearbeitung' }))
    expect(onBack).toHaveBeenCalledWith({ problem: expect.objectContaining({ kind: 'invalid', reason: 'history' }) })
    cleanup()

    // Nothing was refused: the user only wants to change something.
    apiClient.mockResolvedValueOnce(preview)
    const fine = await setup()
    fireEvent.click(screen.getByRole('button', { name: 'Zurück zur Bearbeitung' }))
    expect(fine.onBack).toHaveBeenCalledWith(undefined)
  })

  it('replays an uncertain commit with the same request ID, revision, operations and digest', async () => {
    apiClient
      .mockResolvedValueOnce(preview)
      .mockRejectedValueOnce(new TypeError('connection closed'))
      .mockResolvedValueOnce({ revision: '2', operationIds: ['new-id'] })
    const { request, onCommitted } = await setup()
    confirm()
    const retry = await screen.findByRole('button', { name: 'Speichern erneut versuchen' })
    expect(screen.queryByRole('button', { name: 'Zurück zur Bearbeitung' })).toBeNull()
    fireEvent.click(retry)
    await waitFor(() => expect(onCommitted).toHaveBeenCalledOnce())
    const body = { ...request, digest: preview.digest }
    expect(apiClient).toHaveBeenNthCalledWith(2, '/gear/workshop/commit', expect.objectContaining({ body }))
    expect(apiClient).toHaveBeenNthCalledWith(3, '/gear/workshop/commit', expect.objectContaining({ body }))
  })

  it('lets the owner close after an uncertain commit and reloads the workshop to show whether it was saved', async () => {
    apiClient.mockResolvedValueOnce(preview).mockRejectedValueOnce(new TypeError('connection closed'))
    const { onBack, client } = await setup()
    const invalidate = vi.spyOn(client, 'invalidateQueries')
    confirm()
    await screen.findByRole('button', { name: 'Speichern erneut versuchen' })
    expect(screen.getByRole('alert')).toHaveTextContent('prüfe in der Historie, ob die Änderung schon gespeichert ist')
    fireEvent.click(screen.getByRole('button', { name: 'Schließen' }))
    expect(onBack).toHaveBeenCalledOnce()
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['workshop', 'owner', expect.any(Number)] })
    expect(apiClient).toHaveBeenCalledTimes(2)
  })

  it('discards an old confirmation on account change and suppresses its completion callback', async () => {
    let finish = () => {}
    apiClient.mockResolvedValueOnce(preview).mockImplementationOnce(
      () =>
        new Promise(resolve => {
          finish = () => resolve({ revision: '2', operationIds: ['new-id'] })
        }),
    )
    const { onCommitted } = await setup()
    confirm()
    await screen.findByText('Änderung wird gespeichert…')
    act(() => {
      owner.mockReturnValue('second-owner')
      resetAuthSession()
    })
    await act(async () => {
      finish()
    })
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(onCommitted).not.toHaveBeenCalled()
    expect(apiClient).toHaveBeenCalledTimes(2)
  })
})

it('keeps the way back in place while the preview loads', async () => {
  let answer: (value: unknown) => void = () => {}
  apiClient.mockReturnValueOnce(new Promise(resolve => (answer = resolve)))
  const shown = setup()
  const back = screen.getByRole('button', { name: 'Zurück zur Bearbeitung' })
  back.focus()
  expect(screen.queryByRole('button', { name: 'Änderung übernehmen' })).toBeNull()
  answer(preview)
  await shown
  expect(screen.getByRole('button', { name: 'Zurück zur Bearbeitung' })).toBe(back)
  expect(back).toHaveFocus()
})

it('reviews the exact approved membership transfer before confirming', async () => {
  apiClient
    .mockResolvedValueOnce({
      ...preview,
      issues: [{ key: 'transfer1', code: 'rotation_transfer', severity: 'blocking', target, choices: ['transfer'] }],
    })
    .mockResolvedValueOnce({ ...preview, digest: 'accepted' })
    .mockResolvedValueOnce({ revision: '2', operationIds: ['new-id'] })
  const { request, onCommitted } = await setup()
  fireEvent.click(screen.getByRole('button', { name: 'Gruppenwechsel für Kette Nr. 12 bestätigen' }))
  await screen.findByRole('button', { name: 'Änderung übernehmen' })
  expect(onCommitted).not.toHaveBeenCalled()
  confirm()
  await waitFor(() => expect(onCommitted).toHaveBeenCalledOnce())
  expect(apiClient).toHaveBeenNthCalledWith(
    3,
    '/gear/workshop/commit',
    expect.objectContaining({ body: { ...request, decisions: { transfer1: 'transfer' }, digest: 'accepted' } }),
  )
})

it('asks each merge question and sends the answers as decisions', async () => {
  const bike = { kind: 'gear', id: 'duplicate' }
  const opening = {
    key: 'merge:duplicate:opening:distance_m',
    code: 'mergeOpening',
    severity: 'blocking',
    target: bike,
    parameters: {
      metric: 'distance_m',
      source: { target: bike, at: '2026-01-01T00:00:00Z', value: 120000, source: 'manual', estimated: false },
      primary: { target: bike, at: '2026-01-01T00:00:00Z', value: 80000, source: 'manual', estimated: false },
    },
    choices: ['source', 'primary'],
  }
  const event = {
    key: 'merge:duplicate:event:operation:a:operation:b',
    code: 'mergeDuplicateEvent',
    severity: 'blocking',
    target: bike,
    parameters: {
      source: { kind: 'service', at: '2026-02-03T09:00:00Z' },
      primary: { kind: 'service', at: '2026-02-03T09:00:00Z' },
    },
    choices: ['same', 'separate'],
  }
  apiClient
    .mockResolvedValueOnce({ ...preview, issues: [opening, event] })
    .mockResolvedValueOnce({ ...preview, issues: [event] })
    .mockResolvedValueOnce({ ...preview, digest: 'answered' })
    .mockResolvedValueOnce({ revision: '2', operationIds: ['merge-id'] })
  const { request, onCommitted } = await setup()
  expect(screen.getByRole('button', { name: 'Änderung übernehmen' })).toBeDisabled()
  expect(
    screen.getByRole('group', { name: 'Distanz: Welcher Anfangsstand gilt für Kette Nr. 12?' }),
  ).toBeInTheDocument()
  fireEvent.click(screen.getByRole('button', { name: 'Behalten (80,0 km)' }))
  await screen.findByRole('group', { name: /^Ist das derselbe Eintrag\? Wartung · .+ und Wartung · .+/ })
  fireEvent.click(await screen.findByRole('button', { name: 'Derselbe Eintrag' }))
  await waitFor(() => expect(screen.getByRole('button', { name: 'Änderung übernehmen' })).toBeEnabled())
  confirm()
  await waitFor(() => expect(onCommitted).toHaveBeenCalledOnce())
  expect(apiClient).toHaveBeenNthCalledWith(
    4,
    '/gear/workshop/commit',
    expect.objectContaining({
      body: { ...request, decisions: { [opening.key]: 'primary', [event.key]: 'same' }, digest: 'answered' },
    }),
  )
})

it('waits for one explicit replacement per opening metric and sends the opaque choices', async () => {
  const origin = { kind: 'part', id: 'previous-chain' }
  const distance = {
    key: 'opening:distance',
    code: 'openingReplacement',
    severity: 'blocking',
    target,
    choices: ['option-47', 'none'],
    parameters: {
      metric: 'distance_m',
      alternatives: [
        { choice: 'option-47', origin, value: 300_000, at: '2026-03-01T23:00:00Z', total: 330_000 },
        { choice: 'none', total: 30_000 },
      ],
    },
  }
  const count = {
    ...distance,
    key: 'opening:count',
    choices: ['option-6', 'none'],
    parameters: {
      metric: 'activity_count',
      alternatives: [
        { choice: 'option-6', origin, value: 45, at: '2026-04-01T08:13:00Z', total: 50 },
        { choice: 'none', total: 5 },
      ],
    },
  }
  apiClient
    .mockResolvedValueOnce({
      ...preview,
      names: { [origin.id]: { name: 'Frühere Kette' } },
      issues: [
        distance,
        count,
        {
          key: 'coverage:distance',
          code: 'mergeOpeningCoverage',
          severity: 'blocking',
          target,
          parameters: { metric: 'distance_m', openingAt: '2026-04-01T08:13:00Z', activityIds: ['ride'] },
        },
      ],
      activityTitles: { ride: 'Proberunde' },
    })
    .mockResolvedValueOnce({ ...preview, issues: [count] })
    .mockResolvedValueOnce({ ...preview, digest: 'reviewed' })
    .mockResolvedValueOnce({ revision: '2', operationIds: ['cancel-id'] })
  const { request, onCommitted } = await setup(undefined, false, item =>
    item.id === target.id ? 'Kette Nr. 12' : undefined,
  )
  expect(screen.getByRole('button', { name: 'Änderung übernehmen' })).toBeDisabled()
  expect(screen.getByRole('link', { name: 'Proberunde' })).toBeInTheDocument()
  expect(screen.getByText(/lässt sich die frühere Nutzung nicht korrekt berücksichtigen/)).toBeVisible()
  fireEvent.click(screen.getByRole('button', { name: 'Frühere Kette · 300,0 km am 2. März 2026 · Gesamt 330,0 km' }))
  fireEvent.click(await screen.findByRole('button', { name: 'Keinen verwenden · Gesamt 5' }))
  await waitFor(() => expect(screen.getByRole('button', { name: 'Änderung übernehmen' })).toBeEnabled())
  confirm()
  await waitFor(() => expect(onCommitted).toHaveBeenCalledOnce())
  expect(apiClient).toHaveBeenNthCalledWith(
    4,
    '/gear/workshop/commit',
    expect.objectContaining({
      body: { ...request, decisions: { [distance.key]: 'option-47', [count.key]: 'none' }, digest: 'reviewed' },
    }),
  )
})

it('asks before a recorded mounting yields to the stated one', async () => {
  const overlap = {
    key: 'mountOverlap:part:other:2026-03-10T08:00:00Z:later',
    code: 'mountOverlap',
    severity: 'blocking',
    target,
    parameters: { partId: 'other', start: '2026-03-10T08:00:00Z', later: true },
    choices: ['confirm'],
  }
  apiClient
    .mockResolvedValueOnce({ ...preview, issues: [overlap] })
    .mockResolvedValueOnce({ ...preview, digest: 'confirmed' })
  await setup()
  expect(screen.getByRole('button', { name: 'Änderung übernehmen' })).toBeDisabled()
  expect(screen.getByRole('group', { name: /^Ab 10\. März 2026, 09:00 ist .+ eingetragen\. Soll/ })).toBeInTheDocument()
  fireEvent.click(screen.getByRole('button', { name: 'Ja, so übernehmen' }))
  await waitFor(() => expect(screen.getByRole('button', { name: 'Änderung übernehmen' })).toBeEnabled())
  expect(apiClient).toHaveBeenLastCalledWith(
    '/gear/workshop/preview',
    expect.objectContaining({ body: expect.objectContaining({ decisions: { [overlap.key]: 'confirm' } }) }),
  )
})

it('keeps the handlebar decision blocking and submits only the selected server answer', async () => {
  const issue = {
    key: 'bike:change:handlebar:part',
    code: 'bikeHandlebar',
    severity: 'blocking',
    target,
    parameters: {
      parentId: 'old-bar',
      gearId: 'bike',
      other: 'old-bar',
      nextParentId: 'new-bar',
      transferSlots: { spare: { de: 'Zusatzklemmung', en: 'Spare clamp' } },
      start: '2026-03-10T08:00:00Z',
      position: 'shift_lever_left',
    },
    choices: ['stay', 'transfer:spare'],
  }
  const create = (id: string, name: string) => ({
    ...preview.operations![0],
    id,
    kind: 'create',
    target: { kind: 'part', id },
    data: { identity: { typeKey: 'bike.handlebar', name } },
  })
  apiClient
    .mockResolvedValueOnce({
      ...preview,
      operations: [...preview.operations!, create('new-bar', 'Neuer Lenker')],
      names: { 'old-bar': { name: 'Alter Lenker' }, bike: { name: 'Rad' } },
      issues: [issue],
    })
    .mockResolvedValueOnce({ ...preview, digest: 'answered' })
    .mockResolvedValueOnce({ revision: '2', operationIds: ['new-id'] })
  const { request, onCommitted } = await setup(undefined, false, item =>
    item.id === target.id ? 'Trigger' : undefined,
  )
  expect(screen.getByText('Trigger an Alter Lenker (Rad)')).toBeInTheDocument()
  expect(screen.getByText('Betroffener Platz · Schaltung links')).toBeInTheDocument()
  expect(screen.getByText(/^Ab 10\. März 2026, 09:00/)).toBeInTheDocument()
  expect(screen.getByRole('radio', { name: 'An Alter Lenker belassen (Voreinstellung)' })).toBeChecked()
  expect(screen.queryByRole('radio', { name: /einlagern/ })).toBeNull()
  expect(screen.getByRole('button', { name: 'Änderung übernehmen' })).toBeDisabled()
  expect(apiClient).toHaveBeenCalledTimes(1)
  const transfer = screen.getByRole('radio', { name: 'Auf Neuer Lenker übernehmen · Zusatzklemmung' })
  fireEvent.click(transfer)
  expect(transfer).toBeChecked()
  expect(apiClient).toHaveBeenCalledTimes(1)
  fireEvent.click(screen.getByRole('button', { name: 'Bestätigen' }))
  await waitFor(() => expect(screen.getByRole('button', { name: 'Änderung übernehmen' })).toBeEnabled())
  confirm()
  await waitFor(() => expect(onCommitted).toHaveBeenCalledTimes(1))
  expect(apiClient).toHaveBeenLastCalledWith(
    '/gear/workshop/commit',
    expect.objectContaining({ body: { ...request, decisions: { [issue.key]: 'transfer:spare' }, digest: 'answered' } }),
  )
})

it.each(['bikeCrankMeter', 'bikeCrankArm'])('binds %s to the offered carrier and local slot', async code => {
  const issue = {
    key: 'change:arm:one',
    code,
    severity: 'blocking',
    target,
    parameters: {
      parentId: 'old',
      other: 'old',
      nextParentId: 'new',
      equipped: ['attached'],
      equippedPositions: { attached: code === 'bikeCrankArm' ? 'crank_arm_right' : 'spare' },
      position: 'crank_arm_left',
      transferSlots: { spare: { de: 'Reserve' } },
    },
    choices: ['store', 'transfer:spare', 'stay'],
  }
  apiClient.mockResolvedValueOnce({ ...preview, issues: [issue] }).mockResolvedValueOnce(preview)
  await setup(undefined, false, item => item.id)
  expect(
    screen.getByText(
      `Am Ziel bereits montiert · attached (${code === 'bikeCrankArm' ? 'Kurbelarm rechts' : 'Reserve'})`,
    ),
  ).toBeInTheDocument()
  expect(screen.getByText('Betroffener Platz · Kurbelarm links')).toBeInTheDocument()
  expect(screen.getByRole('radio', { name: /An old belassen/ })).toBeChecked()
  fireEvent.click(screen.getByRole('radio', { name: 'Auf new übernehmen · Reserve' }))
  expect(apiClient).toHaveBeenCalledTimes(1)
  fireEvent.click(screen.getByRole('button', { name: 'Bestätigen' }))
  await waitFor(() =>
    expect(apiClient).toHaveBeenLastCalledWith(
      '/gear/workshop/preview',
      expect.objectContaining({ body: expect.objectContaining({ decisions: { [issue.key]: 'transfer:spare' } }) }),
    ),
  )
})

it('names an equipped meter slot that is not offered for transfer', async () => {
  const occupiedSlot = 'personal.11111111-1111-4111-8111-111111111111'
  const issue = {
    key: 'change:arm:meter',
    code: 'bikeCrankMeter',
    severity: 'blocking',
    target,
    parameters: {
      parentId: 'old',
      nextParentId: 'new',
      equipped: ['attached'],
      equippedPositions: { attached: occupiedSlot },
      transferSlots: {
        spare: { de: 'Reserve' },
        [occupiedSlot]: { de: 'Vorhandener Messplatz' },
      },
    },
    choices: ['stay', 'transfer:spare', 'store'],
  }
  apiClient.mockResolvedValueOnce({ ...preview, issues: [issue] })
  await setup(undefined, false, item => item.id)
  expect(screen.getByText('Am Ziel bereits montiert · attached (Vorhandener Messplatz)')).toBeInTheDocument()
  expect(screen.getByRole('radio', { name: 'Auf new übernehmen · Reserve' })).toBeInTheDocument()
  expect(screen.queryByRole('radio', { name: /Vorhandener Messplatz/ })).toBeNull()
  expect(screen.queryByText(new RegExp(occupiedSlot, 'u'))).toBeNull()
})

it('confirms the immediate carrier separately from a retired ancestor and blocks partial corrections', async () => {
  const issue = {
    key: 'retire:meter',
    code: 'bikeCrankRetire',
    severity: 'blocking',
    target,
    parameters: { parentId: 'Arm', other: 'Garnitur' },
    choices: ['stay'],
  }
  apiClient
    .mockResolvedValueOnce({ ...preview, issues: [issue] })
    .mockResolvedValueOnce({ ...preview, issues: [{ ...issue, code: 'bikeCrankGroup', key: 'group', choices: [] }] })
  await setup(undefined, false, item => (item.id === target.id ? 'Gerät' : item.id))
  expect(screen.getByText('Wird ausgemustert · Garnitur')).toBeInTheDocument()
  expect(screen.getByText(/Erinnerungen ruhen/)).toBeInTheDocument()
  fireEvent.click(screen.getByRole('button', { name: 'Gerät an Arm belassen' }))
  await screen.findByText(/Berichtige den Kurbelarmwechsel/)
  expect(screen.getByRole('button', { name: 'Änderung übernehmen' })).toBeDisabled()
  expect(apiClient).toHaveBeenLastCalledWith(
    '/gear/workshop/preview',
    expect.objectContaining({ body: expect.objectContaining({ decisions: { [issue.key]: 'stay' } }) }),
  )
})

it('waits for explicit confirmation of the preselected direct attachment', async () => {
  const issue = {
    key: 'bike:change:direct:part',
    code: 'bikeDirect',
    severity: 'blocking',
    target,
    parameters: { gearId: 'bike' },
    choices: ['transfer', 'stay', 'store'],
  }
  apiClient.mockResolvedValueOnce({ ...preview, issues: [issue] }).mockResolvedValueOnce(preview)
  await setup(undefined, false, item => (item.id === 'bike' ? 'Tourenrad' : 'Hebel'))
  expect(screen.getByRole('radio', { name: 'An Tourenrad belassen (Voreinstellung)' })).toBeChecked()
  expect(apiClient).toHaveBeenCalledTimes(1)
  fireEvent.click(screen.getByRole('button', { name: 'Bestätigen' }))
  await waitFor(() => expect(screen.getByRole('button', { name: 'Änderung übernehmen' })).toBeEnabled())
  expect(apiClient).toHaveBeenLastCalledWith(
    '/gear/workshop/preview',
    expect.objectContaining({ body: expect.objectContaining({ decisions: { [issue.key]: 'stay' } }) }),
  )
})

it('lets the owner keep later work on a part that a swap no longer installs', async () => {
  const follower = {
    key: 'replacement:swap-op:service-op',
    code: 'replacement_follower',
    severity: 'blocking',
    target,
    parameters: { changeId: 'swap-op', operationId: 'service-op', at: '2026-03-10T08:00:00Z', kind: 'service' },
    choices: ['retain'],
  }
  apiClient
    .mockResolvedValueOnce({ ...preview, issues: [follower] })
    .mockResolvedValueOnce({ ...preview, digest: 'retained' })
    .mockResolvedValueOnce({ revision: '2', operationIds: ['new-id'] })
  const { request, onCommitted } = await setup()
  expect(screen.getByRole('button', { name: 'Änderung übernehmen' })).toBeDisabled()
  expect(
    screen.getByText(
      'Ein späterer Vorgang betrifft ein Teil, dessen Einbau jetzt wegfällt. Behalte ihn unverändert oder korrigiere bzw. storniere ihn mit.',
    ),
  ).toBeInTheDocument()
  expect(
    screen.getByRole('group', {
      name: 'Wartung am 10. März 2026, 09:00 an Kette Nr. 12 baut auf einem Einbau auf, der jetzt wegfällt. Soll dieser Eintrag unverändert bleiben?',
    }),
  ).toBeInTheDocument()
  fireEvent.click(screen.getByRole('button', { name: 'Unverändert behalten' }))
  await waitFor(() => expect(screen.getByRole('button', { name: 'Änderung übernehmen' })).toBeEnabled())
  confirm()
  await waitFor(() => expect(onCommitted).toHaveBeenCalledOnce())
  expect(apiClient).toHaveBeenNthCalledWith(
    2,
    '/gear/workshop/preview',
    expect.objectContaining({ body: { ...request, decisions: { [follower.key]: 'retain' } } }),
  )
  expect(apiClient).toHaveBeenNthCalledWith(
    3,
    '/gear/workshop/commit',
    expect.objectContaining({ body: { ...request, decisions: { [follower.key]: 'retain' }, digest: 'retained' } }),
  )
})

it('warns of a part of another kind without keeping the change off', async () => {
  const issue = { key: 'type:part', code: 'incompatibleType', severity: 'warning', target }
  apiClient.mockResolvedValueOnce({ ...preview, issues: [issue] })
  await setup()
  expect(screen.getByText('Der Teiletyp passt nicht an diesen Platz.')).toBeInTheDocument()
  expect(screen.getByRole('button', { name: 'Änderung übernehmen' })).toBeEnabled()
})

it('formats the amounts of a possibly duplicate booking in the user language', async () => {
  const bike = { kind: 'gear', id: 'duplicate' }
  apiClient.mockResolvedValueOnce({
    ...preview,
    issues: [
      {
        key: 'merge:duplicate:event:posting:a:posting:b',
        code: 'mergeDuplicateEvent',
        severity: 'blocking',
        target: bike,
        parameters: {
          source: { kind: 'cost', amount: '1234.5', currency: 'EUR' },
          primary: { kind: 'cost', amount: '12', currency: 'EUR' },
        },
        choices: ['same', 'separate'],
      },
    ],
  })
  await setup()
  expect(
    screen.getByRole('group', {
      name: /^Ist das derselbe Eintrag\? Buchung · 1\.234,50\s€ und Buchung · 12,00\s€$/,
    }),
  ).toBeInTheDocument()
})

describe('Answers to preview questions', () => {
  const bike = { kind: 'gear', id: 'duplicate' }
  const opening = {
    key: 'merge:duplicate:opening:distance_m',
    code: 'mergeOpening',
    severity: 'blocking',
    target: bike,
    parameters: {
      metric: 'distance_m',
      source: { target: bike, at: '2026-01-01T00:00:00Z', value: 120000, source: 'manual', estimated: false },
      primary: { target: bike, at: '2026-01-01T00:00:00Z', value: 80000, source: 'manual', estimated: false },
    },
    choices: ['source', 'primary'],
  }

  it('keeps an answer when the preview is refreshed after a stale commit', async () => {
    apiClient
      .mockResolvedValueOnce({ ...preview, issues: [opening] })
      .mockResolvedValueOnce({ ...preview, digest: 'answered' })
      .mockRejectedValueOnce(new ApiError(409, 'changed'))
      .mockResolvedValueOnce({ ...preview, revision: '2', issues: [opening] })
      .mockResolvedValueOnce({ ...preview, revision: '2', digest: 'answered-again' })
      .mockResolvedValueOnce({ revision: '3', operationIds: ['new-id'] })
    const { request, onCommitted } = await setup()
    fireEvent.click(screen.getByRole('button', { name: 'Behalten (80,0 km)' }))
    await waitFor(() => expect(screen.getByRole('button', { name: 'Änderung übernehmen' })).toBeEnabled())
    confirm()
    fireEvent.click(await screen.findByRole('button', { name: 'Erneut prüfen' }))
    await waitFor(() => expect(screen.getByRole('button', { name: 'Änderung übernehmen' })).toBeEnabled())
    expect(screen.queryByRole('group')).toBeNull()
    expect(apiClient).toHaveBeenNthCalledWith(
      5,
      '/gear/workshop/preview',
      expect.objectContaining({ body: { ...request, revision: '2', decisions: { [opening.key]: 'primary' } } }),
    )
    confirm()
    await waitFor(() => expect(onCommitted).toHaveBeenCalledOnce())
    expect(apiClient).toHaveBeenNthCalledWith(
      6,
      '/gear/workshop/commit',
      expect.objectContaining({
        body: { ...request, revision: '2', decisions: { [opening.key]: 'primary' }, digest: 'answered-again' },
      }),
    )
  })

  it('applies answers of an amended batch only to the questions its preview asks', async () => {
    const seen: Record<string, string>[] = []
    apiClient
      .mockResolvedValueOnce({ ...preview, issues: [opening] })
      .mockResolvedValueOnce({ ...preview, digest: 'answered' })
    const request = createWorkshopRequest('1', changes)
    render(
      <QueryClientProvider client={new QueryClient()}>
        <ChangePreview
          request={request}
          zone="Europe/Berlin"
          onBack={vi.fn()}
          onCommitted={vi.fn()}
          refreshRequest={() => Promise.resolve(request)}
          answers={{ [opening.key]: 'primary', 'transfer:gone': 'transfer' }}
        >
          {(_, answers) => {
            seen.push(answers)
            return null
          }}
        </ChangePreview>
      </QueryClientProvider>,
    )
    await waitFor(() => expect(screen.getByRole('button', { name: 'Änderung übernehmen' })).toBeEnabled())
    expect(apiClient).toHaveBeenNthCalledWith(1, '/gear/workshop/preview', expect.objectContaining({ body: request }))
    expect(apiClient).toHaveBeenNthCalledWith(
      2,
      '/gear/workshop/preview',
      expect.objectContaining({ body: { ...request, decisions: { [opening.key]: 'primary' } } }),
    )
    // Answers travel on to a further amendment of the batch.
    expect(seen.at(-1)).toEqual({ [opening.key]: 'primary', 'transfer:gone': 'transfer' })
  })
})

describe('a refused change', () => {
  const refuse = (status: number, error: string, details?: Record<string, unknown>) =>
    new ApiError(status, '{}', { error, details })

  it.each([
    [refuse(409, 'workshop_busy'), 'Gerade wird eine andere Änderung'],
    [refuse(409, 'workshop_busy', { running: 'import' }), 'Gerade läuft ein Import'],
    [refuse(409, 'workshop_changed'), 'wurde inzwischen geändert'],
    [refuse(409, 'workshop_changed', { running: 'import' }), 'Gerade läuft ein Import'],
    [refuse(422, 'workshop_invalid', { reason: 'unsettled' }), 'noch Punkte zu klären'],
  ])('checks the same entries again on request: %s', async (error, message) => {
    apiClient
      .mockResolvedValueOnce(preview)
      .mockRejectedValueOnce(error)
      .mockResolvedValueOnce({ ...preview, revision: '2' })
    const { request } = await setup()
    confirm()
    expect(await screen.findByRole('alert')).toHaveTextContent(message)
    fireEvent.click(screen.getByRole('button', { name: 'Erneut prüfen' }))
    await screen.findByRole('button', { name: 'Änderung übernehmen' })
    expect(apiClient).toHaveBeenLastCalledWith(
      '/gear/workshop/preview',
      expect.objectContaining({ body: { ...request, revision: '2' } }),
    )
  })

  it.each([
    [refuse(422, 'workshop_invalid', { reason: 'history' }), 'widerspricht der erfassten Historie'],
    [refuse(422, 'workshop_invalid', { reason: 'too_many_changes' }), 'höchstens 500'],
    [refuse(422, 'workshop_invalid', { reason: 'later_condition' }), 'lässt sich so nicht übernehmen'],
    [refuse(404, 'workshop_not_found'), 'nicht mehr vorhanden'],
    [refuse(422, 'workshop_invalid', { reason: 'history', partId: 7, operationId: {} }), 'widerspricht der erfassten'],
  ])('names the cause and offers only the way back to the entries: %s', async (error, message) => {
    apiClient.mockResolvedValueOnce(preview).mockRejectedValueOnce(error)
    const { onBack } = await setup()
    confirm()
    expect(await screen.findByRole('alert')).toHaveTextContent(message)
    expect(screen.queryByRole('button', { name: /Erneut prüfen|erneut versuchen/ })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Zurück zur Bearbeitung' }))
    expect(onBack).toHaveBeenCalledOnce()
  })

  it.each([500, 503, 504])('treats a server failure (%d) as an unconfirmed save', async status => {
    apiClient.mockResolvedValueOnce(preview).mockRejectedValueOnce(refuse(status, 'workshop_failed'))
    await setup()
    confirm()
    expect(await screen.findByRole('alert')).toHaveTextContent('Das Speichern konnte nicht bestätigt werden')
    expect(screen.getByRole('button', { name: 'Speichern erneut versuchen' })).toBeEnabled()
  })

  it('names the entry it contradicts and leads there beside the open change', async () => {
    const details = { reason: 'history', partId: 'chain', operationId: 'op-7', at: '2026-03-02T09:00:00Z' }
    apiClient.mockResolvedValueOnce(preview).mockRejectedValueOnce(refuse(422, 'workshop_invalid', details))
    await setup()
    confirm()
    expect(await screen.findByRole('alert')).toHaveTextContent(/Eintrag zu Kette Nr\. 12 vom 2\. März 2026/)
    const link = screen.getByRole('link', { name: 'Eintrag ansehen' })
    expect(link).toHaveAttribute('href', '/gear?tab=history&component=chain&focus=op-7')
    expect(link).toHaveAttribute('target', '_blank')
  })

  it.each([
    [{ chain: { name: 'Kette', number: 3 } }, 'Betroffen ist ein Eintrag zu Kette #3.'],
    [undefined, 'Betroffen ist ein Eintrag zu Unbekanntes Teil.'],
  ])('names the item with the name the server sends when the page does not know it: %j', (names, text) => {
    const entry = { target: { kind: 'part' as const, id: 'chain' }, names }
    render(<ContradictedEntry problem={{ kind: 'invalid', issues: [], entry }} targetLabel={() => undefined} />, {
      wrapper: MemoryRouter,
    })
    expect(screen.getByText(text, { exact: false })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Eintrag ansehen' })).toHaveAttribute(
      'href',
      '/gear?tab=history&component=chain',
    )
  })
})

it('confirms two remotes on one side independently when changing the handlebar', async () => {
  const issues = ['Dropper', 'Lockout'].map(id => ({
    key: 'bike:change:handlebar:' + id,
    code: 'bikeHandlebar',
    severity: 'blocking',
    target: { kind: 'part', id },
    parameters: { parentId: 'Alt', nextParentId: 'Neu', gearId: 'Rad', position: 'handlebar_remote_left' },
    choices: ['stay', 'transfer'],
  }))
  apiClient
    .mockResolvedValueOnce({ ...preview, issues })
    .mockResolvedValueOnce({ ...preview, issues: [issues[1]] })
    .mockResolvedValueOnce({ ...preview, digest: 'answered' })
    .mockResolvedValueOnce({ revision: '2', operationIds: ['move'] })
  const { request, onCommitted } = await setup(undefined, false, item => item.id)
  expect(screen.getAllByText('Betroffener Platz · Fernbedienung links')).toHaveLength(2)
  const first = within(screen.getByRole('group', { name: /Dropper/ }))
  const second = within(screen.getByRole('group', { name: /Lockout/ }))
  fireEvent.click(first.getByRole('radio', { name: 'Auf Neu übernehmen' }))
  expect(second.getByRole('radio', { name: /An Alt belassen/ })).toBeChecked()
  fireEvent.click(first.getByRole('button', { name: 'Bestätigen' }))
  await waitFor(() => expect(screen.queryByRole('group', { name: /Dropper/ })).toBeNull())
  const remaining = within(await screen.findByRole('group', { name: /Lockout/ }))
  fireEvent.click(remaining.getByRole('button', { name: 'Bestätigen' }))
  await waitFor(() => expect(screen.getByRole('button', { name: 'Änderung übernehmen' })).toBeEnabled())
  confirm()
  await waitFor(() => expect(onCommitted).toHaveBeenCalledOnce())
  expect(apiClient).toHaveBeenLastCalledWith(
    '/gear/workshop/commit',
    expect.objectContaining({
      body: { ...request, decisions: { [issues[0].key]: 'transfer', [issues[1].key]: 'stay' }, digest: 'answered' },
    }),
  )
})
