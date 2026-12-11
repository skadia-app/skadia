import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import ChatWriteTrustSettings from '@/components/ChatWriteTrustSettings'
import type { ChatWriteTrust } from '@/api/chat'
import { ToastContainer } from '@/components/Toast'
import { ToastProvider } from '@/lib/toast'

const HASH_A = 'a'.repeat(64)
const HASH_B = 'b'.repeat(64)

function state(overrides: Partial<ChatWriteTrust> = {}): ChatWriteTrust {
  return {
    active_model_label: 'model-a',
    active_identity_hash: HASH_A,
    level: 'ask',
    effective_level: 'ask',
    inactive_reason: 'model_not_trusted',
    max_level: 'auto_single',
    auto_all_available: false,
    models: [],
    ...overrides,
  }
}

function jsonResponse(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
}

function renderSettings() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <ToastProvider>
        <ChatWriteTrustSettings />
        <ToastContainer />
      </ToastProvider>
    </QueryClientProvider>,
  )
}

function mockApi(initial: ChatWriteTrust, put?: (body: unknown) => Response | undefined) {
  const calls: Array<{ method: string; url: string; body?: unknown }> = []
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const method = init?.method ?? 'GET'
    const body = init?.body ? JSON.parse(init.body as string) : undefined
    calls.push({ method, url: String(input), body })
    if (method === 'GET') return jsonResponse(initial)
    if (method === 'PUT') return put?.(body) ?? jsonResponse(initial)
    return jsonResponse(initial)
  })
  vi.stubGlobal('fetch', fetchMock)
  return calls
}

describe('ChatWriteTrustSettings', () => {
  beforeEach(() => {
    vi.unstubAllGlobals()
  })

  it('shows the active model, its level and the instance limit', async () => {
    mockApi(state({ level: 'auto_single', effective_level: 'auto_single', inactive_reason: null }))
    renderSettings()

    expect(await screen.findByText('Stufe für das Modell model-a')).toBeInTheDocument()
    expect(screen.getByRole('radio', { name: /Einzelne Änderungen automatisch/ })).toBeChecked()
    expect(
      screen.getByText(/Höchste Stufe, die diese Instanz erlaubt: Einzelne Änderungen automatisch/),
    ).toBeInTheDocument()
    expect(screen.getByText(/Gerade wirksam: Einzelne Änderungen automatisch/)).toBeInTheDocument()
  })

  it('saves ask and auto_single without a confirmation dialog', async () => {
    const calls = mockApi(state())
    renderSettings()

    fireEvent.click(await screen.findByRole('radio', { name: /Einzelne Änderungen automatisch/ }))

    await waitFor(() =>
      expect(calls.find(c => c.method === 'PUT')?.body).toEqual({
        level: 'auto_single',
        confirm_auto_all: false,
        expected_identity_hash: HASH_A,
      }),
    )
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it('names the shown model when switching back to ask', async () => {
    const calls = mockApi(state({ level: 'auto_single', effective_level: 'auto_single', inactive_reason: null }))
    renderSettings()

    fireEvent.click(await screen.findByRole('radio', { name: /Immer fragen/ }))

    await waitFor(() =>
      expect(calls.find(c => c.method === 'PUT')?.body).toEqual({
        level: 'ask',
        confirm_auto_all: false,
        expected_identity_hash: HASH_A,
      }),
    )
  })

  it('disables levels above the instance limit and explains why', async () => {
    const calls = mockApi(state({ max_level: 'auto_single' }))
    renderSettings()

    const autoAll = await screen.findByRole('radio', { name: /Alle Änderungen automatisch/ })
    expect(autoAll).toBeDisabled()
    expect(screen.getByText('Auf dieser Instanz nicht erlaubt')).toBeInTheDocument()
    fireEvent.click(autoAll)
    expect(calls.filter(c => c.method === 'PUT')).toHaveLength(0)
  })

  it('sends confirm_auto_all only after the warning dialog is confirmed', async () => {
    const calls = mockApi(state({ max_level: 'auto_all', auto_all_available: true }))
    renderSettings()

    fireEvent.click(await screen.findByRole('radio', { name: /Alle Änderungen automatisch/ }))

    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText(/auch für Änderungen, die Daten löschen/)).toBeInTheDocument()
    expect(within(dialog).getByText(/Tags zusammenführen/)).toBeInTheDocument()
    expect(calls.filter(c => c.method === 'PUT')).toHaveLength(0)

    fireEvent.click(within(dialog).getByRole('button', { name: 'Alles automatisch erlauben' }))

    await waitFor(() =>
      expect(calls.find(c => c.method === 'PUT')?.body).toEqual({
        level: 'auto_all',
        confirm_auto_all: true,
        expected_identity_hash: HASH_A,
      }),
    )
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  })

  it('does not save auto_all when the dialog is cancelled', async () => {
    const calls = mockApi(state({ max_level: 'auto_all', auto_all_available: true }))
    renderSettings()

    fireEvent.click(await screen.findByRole('radio', { name: /Alle Änderungen automatisch/ }))
    fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Abbrechen' }))

    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(calls.filter(c => c.method === 'PUT')).toHaveLength(0)
  })

  it('explains an instance limit that lowers the stored level', async () => {
    mockApi(
      state({
        level: 'auto_all',
        effective_level: 'auto_single',
        inactive_reason: 'instance_limit',
        max_level: 'auto_single',
        models: [
          {
            identity_hash: HASH_A,
            model_label: 'model-a',
            level: 'auto_all',
            active: true,
            created_at: '2026-12-01T00:00:00Z',
            updated_at: '2026-12-01T00:00:00Z',
          },
        ],
      }),
    )
    renderSettings()

    expect(
      await screen.findByText(/Diese Instanz erlaubt höchstens „Einzelne Änderungen automatisch“/),
    ).toBeInTheDocument()
  })

  it('lists saved models and removes one', async () => {
    const calls = mockApi(
      state({
        models: [
          {
            identity_hash: HASH_B,
            model_label: 'model-b',
            level: 'auto_single',
            active: false,
            created_at: '2026-12-01T00:00:00Z',
            updated_at: '2026-12-01T00:00:00Z',
          },
        ],
      }),
    )
    renderSettings()

    expect(await screen.findByText('model-b')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'model-b aus der Liste entfernen' }))

    await waitFor(() =>
      expect(calls.find(c => c.method === 'DELETE')?.url).toContain(`/chat/write-trust/models/${HASH_B}`),
    )
  })

  it('shows a notice instead of the controls without a resolvable model', async () => {
    mockApi(state({ active_model_label: null, active_identity_hash: null, inactive_reason: 'model_unavailable' }))
    renderSettings()

    expect(await screen.findByText(/Es ist kein Chat-Modell eingerichtet/)).toBeInTheDocument()
    expect(screen.queryByRole('radio')).not.toBeInTheDocument()
  })

  it('shows an error toast when the instance limit rejects the level', async () => {
    mockApi(state({ max_level: 'auto_all', auto_all_available: true }), () =>
      jsonResponse({ error: 'chat_write_trust.instance_limit', message: 'limit', details: { max_level: 'ask' } }, 409),
    )
    renderSettings()

    fireEvent.click(await screen.findByRole('radio', { name: /Einzelne Änderungen automatisch/ }))

    expect(await screen.findByText('Diese Stufe erlaubt die Instanz nicht')).toBeInTheDocument()
  })

  it('reloads and reports a model change instead of claiming success', async () => {
    const calls = mockApi(state(), () =>
      jsonResponse(
        { error: 'chat_write_trust.model_changed', message: 'changed', details: { active_identity_hash: HASH_B } },
        409,
      ),
    )
    renderSettings()

    fireEvent.click(await screen.findByRole('radio', { name: /Einzelne Änderungen automatisch/ }))

    expect(await screen.findByText(/Das Chat-Modell hat sich geändert/)).toBeInTheDocument()
    await waitFor(() => expect(calls.filter(c => c.method === 'GET')).toHaveLength(2))
    expect(screen.getByRole('radio', { name: /Immer fragen/ })).toBeChecked()
  })

  it('sends the model shown when the warning opened and reports a model change', async () => {
    const calls = mockApi(state({ max_level: 'auto_all', auto_all_available: true }), () =>
      jsonResponse({ error: 'chat_write_trust.model_changed', message: 'changed' }, 409),
    )
    renderSettings()

    fireEvent.click(await screen.findByRole('radio', { name: /Alle Änderungen automatisch/ }))
    fireEvent.click(
      within(await screen.findByRole('dialog')).getByRole('button', { name: 'Alles automatisch erlauben' }),
    )

    expect(await screen.findByText(/Das Chat-Modell hat sich geändert/)).toBeInTheDocument()
    expect(calls.find(c => c.method === 'PUT')?.body).toMatchObject({ expected_identity_hash: HASH_A })
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
  })
})
