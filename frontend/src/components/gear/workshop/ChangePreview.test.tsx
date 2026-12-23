import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import i18n from 'i18next'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiError } from '@/api/client'
import type { WorkshopPreview } from '@/api/workshop'
import { resetAuthSession } from '@/lib/authSession'
import { ChangePreview } from './ChangePreview'
import { createWorkshopRequest } from './changeRequest'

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

async function setup(direct = false) {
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
        targetLabel={() => 'Kette Nr. 12'}
      />
    </QueryClientProvider>,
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
    const { onBack } = await setup(true)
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

  it('leads a refused batch that must not be sent again back to its editor', async () => {
    apiClient.mockResolvedValueOnce(preview).mockRejectedValueOnce(new ApiError(409, 'changed'))
    const { onBack, client } = await setup()
    const invalidate = vi.spyOn(client, 'invalidateQueries')
    confirm()
    expect(await screen.findByRole('alert')).toHaveTextContent('Geh zurück')
    expect(screen.queryByRole('button', { name: 'Vorschau aktualisieren' })).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Zurück zur Bearbeitung' }))
    expect(invalidate).toHaveBeenCalledOnce()
    expect(onBack).toHaveBeenCalledOnce()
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

it('warns of a part of another kind without keeping the change off', async () => {
  const issue = { key: 'type:part', code: 'incompatibleType', severity: 'warning', target }
  apiClient.mockResolvedValueOnce({ ...preview, issues: [issue] })
  await setup()
  expect(screen.getByText('Der Teiletyp passt nicht an diesen Platz.')).toBeInTheDocument()
  expect(screen.getByRole('button', { name: 'Änderung übernehmen' })).toBeEnabled()
})

describe('a refused change', () => {
  const refuse = (status: number, error: string, details?: Record<string, unknown>) =>
    new ApiError(status, '{}', { error, details })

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
})
