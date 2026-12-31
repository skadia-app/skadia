import '@testing-library/jest-dom'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import ChatPage from './ChatPage'
import { ToastContainer } from '@/components/Toast'
import { ToastProvider } from '@/lib/toast'
import { createSession, getChatWriteTrust, getMessages, listSessions, type ChatMessage } from '@/api/chat'
import { i18n } from '@/i18n/i18n'
import { clearToken, redirectToLogin, refreshToken } from '@/lib/auth'

vi.mock('@/api/chat', async importOriginal => ({
  ...(await importOriginal<typeof import('@/api/chat')>()),
  listSessions: vi.fn(),
  createSession: vi.fn(),
  getMessages: vi.fn(),
  deleteSession: vi.fn(),
  getChatWriteTrust: vi.fn(),
  setSessionWriteTrust: vi.fn(),
}))

vi.mock('@/lib/auth', () => ({
  getToken: vi.fn(() => null),
  refreshToken: vi.fn(async () => false),
  clearToken: vi.fn(),
  redirectToLogin: vi.fn(),
}))

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'de', units: 'metric' }),
}))

const sessions = [
  {
    id: 'session-1',
    title: 'Chat 1',
    created_at: '2026-05-13T08:00:00Z',
    updated_at: '2026-05-13T08:00:00Z',
  },
  {
    id: 'session-2',
    title: 'Chat 2',
    created_at: '2026-05-13T09:00:00Z',
    updated_at: '2026-05-13T09:00:00Z',
  },
]

function renderPage() {
  return render(
    <ToastProvider>
      <ChatPage />
      <ToastContainer />
    </ToastProvider>,
  )
}

function sseResponse(events: Array<Record<string, unknown>>): Response {
  const encoder = new TextEncoder()
  return new Response(
    new ReadableStream({
      start(controller) {
        for (const event of events) {
          controller.enqueue(encoder.encode(`data: ${JSON.stringify(event)}\n\n`))
        }
        controller.close()
      },
    }),
    { status: 200, headers: { 'Content-Type': 'text/event-stream' } },
  )
}

function pendingSseResponse(): Response {
  return new Response(
    new ReadableStream({
      start() {
        // Keep the stream open so the page remains in the streaming state.
      },
    }),
    { status: 200, headers: { 'Content-Type': 'text/event-stream' } },
  )
}

function createDeferredSSE() {
  const encoder = new TextEncoder()
  let controller!: ReadableStreamDefaultController<Uint8Array>
  const response = new Response(
    new ReadableStream({
      start(streamController) {
        controller = streamController
      },
    }),
    { status: 200, headers: { 'Content-Type': 'text/event-stream' } },
  )
  return {
    response,
    emit(event: Record<string, unknown>) {
      controller.enqueue(encoder.encode(`data: ${JSON.stringify(event)}\n\n`))
    },
    close() {
      controller.close()
    },
  }
}

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>(res => {
    resolve = res
  })
  return { promise, resolve }
}

async function sendMessage(text = 'Bitte vorbereiten') {
  const input = await screen.findByPlaceholderText('Frag mich etwas…')
  fireEvent.change(input, { target: { value: text } })
  fireEvent.keyDown(input, { key: 'Enter' })
}

describe('ChatPage', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.mocked(listSessions).mockResolvedValue(sessions)
    vi.mocked(getMessages).mockResolvedValue([])
    vi.mocked(getChatWriteTrust).mockRejectedValue(new Error('not needed'))
  })

  const reply = {
    id: 'm-assistant',
    session_id: 'session-1',
    role: 'assistant',
    created_at: '2026-12-01T10:00:00Z',
  } as const

  it('keeps both failed checks and translates only the exact closing text live and after reload', async () => {
    const code_text = 'I could not check the data just now.'
    // A preface with unfinished Markdown must not swallow the fixed reply.
    const preface = 'Ich schaue nach.\n\n~~~'
    const metadata = { code: 'read_failed', code_text, read_status: 'failed', stop_reason: 'hop_limit' } as const
    const base = { tool: 'run_sql', tool_call_id: 'same' }
    const first = { call_index: 1, outcome: 'failed', reason_code: 'sql_field' } as const
    const second = { call_index: 2, outcome: 'failed', reason_code: 'sql_source' } as const
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        sseResponse([
          { type: 'chat.chunk', delta: preface },
          { type: 'chat.tool_call', ...base, call_index: 1 },
          { type: 'chat.tool_result', ...base, ...first, summary: 'technical detail' },
          {
            type: 'chat.tool_result',
            ...base,
            ...second,
            summary: 'other technical detail',
            model_result: 'hidden data',
          },
          { type: 'chat.chunk', delta: '\n\n' + code_text },
          { type: 'chat.done', ...metadata },
        ]),
      ),
    )
    async function check() {
      const failure = await screen.findByText('Ich konnte die Daten gerade nicht prüfen.')
      expect(failure.closest('code')).toBeNull()
      expect(screen.getByText('Ich schaue nach.')).toBeInTheDocument()
      expect(screen.queryByText(code_text)).not.toBeInTheDocument()
      expect(screen.getByText(/möglicherweise unvollständig/)).toBeInTheDocument()
      const cards = screen.getAllByRole('button', { name: /run_sql.*Fehlgeschlagen/ })
      expect(cards).toHaveLength(2)
      fireEvent.click(cards[0])
      expect(screen.getByText(/ungültiges Feld/)).toBeInTheDocument()
      expect(screen.queryByText(/Datenquelle ist unbekannt/)).not.toBeInTheDocument()
      fireEvent.click(cards[1])
      expect(screen.getByText(/Datenquelle ist unbekannt/)).toBeInTheDocument()
      expect(screen.queryByText(/technical detail|hidden data/)).not.toBeInTheDocument()
    }
    const live = renderPage()
    await sendMessage()
    await check()
    live.unmount()
    vi.mocked(getMessages).mockResolvedValueOnce([
      {
        ...reply,
        content: preface + '\n\n' + code_text,
        metadata,
        tool_calls: [
          { tool: base.tool, id: base.tool_call_id, ...first, result: 'technical detail' },
          { tool: base.tool, id: base.tool_call_id, ...second, result: 'other technical detail' },
        ],
      },
    ])
    renderPage()
    await check()
  })

  it('shows the localized invalid_input reason live and in reloaded history', async () => {
    const base = { tool: 'bulk_tag_activities', tool_call_id: 'call-invalid', call_index: 1 }
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        sseResponse([
          { type: 'chat.tool_call', ...base },
          {
            type: 'chat.tool_result',
            ...base,
            outcome: 'failed',
            reason_code: 'invalid_input',
            summary: 'selection requires at least one filter',
          },
          { type: 'chat.chunk', delta: 'Bitte grenze die Auswahl ein.' },
          { type: 'chat.done' },
        ]),
      ),
    )

    async function check() {
      expect(await screen.findByText('Bitte grenze die Auswahl ein.')).toBeInTheDocument()
      const card = screen.getByRole('button', { name: /bulk_tag_activities.*Fehlgeschlagen/ })
      fireEvent.click(card)
      expect(screen.getByText('Die Angaben für das Tool sind ungültig oder fehlen.')).toBeInTheDocument()
      expect(screen.queryByText(/selection requires/)).not.toBeInTheDocument()
    }

    const live = renderPage()
    await sendMessage()
    await check()
    live.unmount()

    vi.mocked(getMessages).mockResolvedValueOnce([
      {
        ...reply,
        content: 'Bitte grenze die Auswahl ein.',
        tool_calls: [
          {
            tool: base.tool,
            id: base.tool_call_id,
            call_index: base.call_index,
            outcome: 'failed',
            reason_code: 'invalid_input',
            result: 'selection requires at least one filter',
          },
        ],
      },
    ])
    renderPage()
    await check()
  })

  it('shows a corrected read beside a failed attempt and distinguishes counts from limited details', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        sseResponse([
          { type: 'chat.tool_result', call_index: 1, tool: 'run_sql', outcome: 'failed', reason_code: 'sql_catalog' },
          {
            type: 'chat.tool_result',
            call_index: 2,
            tool: 'gear_component_detail',
            outcome: 'succeeded',
            coverage: 'unknown',
            summary: '[]',
          },
          {
            type: 'chat.tool_result',
            call_index: 3,
            tool: 'query_gear_maintenance',
            outcome: 'succeeded',
            coverage: 'complete',
            details_limited: true,
            summary: '{"summary":{"overdue":2},"id":9007199254740993}',
          },
          { type: 'chat.chunk', delta: 'Zwei Intervalle sind fällig.' },
          { type: 'chat.done', read_status: 'mixed' },
        ]),
      ),
    )
    renderPage()
    await sendMessage()
    expect(await screen.findByText('Nicht alle Abfragen waren erfolgreich.')).toBeInTheDocument()
    expect(screen.getByText('Zwei Intervalle sind fällig.')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /run_sql.*Fehlgeschlagen/ })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /gear_component_detail.*Ausgeführt/ })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /query_gear_maintenance.*Ausgeführt.*Details gekürzt/ }))
    expect(screen.getByText('Vollständige Zählung für die Abfrage.')).toBeInTheDocument()
    expect(screen.getByText(/9007199254740993/)).toBeInTheDocument()
  })

  it('keeps decisions on the correct calls without treating approvals as execution', async () => {
    const stream = createDeferredSSE()
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => stream.response),
    )
    const first = {
      confirmation_id: '11111111-2222-4333-8444-555555555555',
      tool: 'rename_activity',
      tool_call_id: 'same',
      call_index: 1,
    }
    const second = { ...first, call_index: 2 }
    const third = { ...first, call_index: 3 }
    const manual = { ...first, summary: 'First request' }
    const automatic = { ...second, summary: 'Second request' }
    const live = renderPage()
    await sendMessage()
    stream.emit({ type: 'chat.tool_call', ...first })
    expect(await screen.findByRole('button', { name: /rename_activity.*Läuft/ })).toBeInTheDocument()
    stream.emit({
      type: 'chat.tool_confirm_request',
      ...manual,
      expires_at_iso: new Date(Date.now() + 60_000).toISOString(),
    })
    expect(await screen.findByRole('button', { name: /rename_activity.*Wartet auf Bestätigung/ })).toBeInTheDocument()
    stream.emit({ type: 'chat.tool_confirmed', ...first })
    expect(await screen.findByText('Bestätigt')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /Ausgeführt/ })).not.toBeInTheDocument()
    stream.emit({ type: 'chat.tool_result', ...first, outcome: 'failed' })
    stream.emit({ type: 'chat.tool_call', ...second })
    stream.emit({ type: 'chat.tool_auto_confirmed', ...automatic, confirmation_source: 'auto_single' })
    stream.emit({ type: 'chat.tool_result', ...second, outcome: 'succeeded' })
    stream.emit({ type: 'chat.tool_result', ...third, outcome: 'succeeded', source: 'prior_action' })
    stream.emit({ type: 'chat.done', read_status: 'none' })
    stream.close()
    async function check() {
      expect(await screen.findByText('Kein neuer Datenabruf')).toBeInTheDocument()
      expect(screen.getByRole('button', { name: /rename_activity.*Fehlgeschlagen/ })).toBeInTheDocument()
      expect(screen.getByRole('button', { name: /rename_activity.*Frühere Aktion.*Ausgeführt/ })).toBeInTheDocument()
      expect(screen.getAllByRole('button', { name: /rename_activity.*Ausgeführt/ })).toHaveLength(2)
      expect(screen.getByText('Bestätigt')).toBeInTheDocument()
      expect(screen.getByText(/Automatisch bestätigt/)).toBeInTheDocument()
      expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
      const [manualCall, automaticCall] = screen.getAllByRole('group', { name: 'rename_activity' })
      expect(within(manualCall).getByText('First request')).toBeInTheDocument()
      expect(within(manualCall).getByRole('button', { name: /Fehlgeschlagen/ })).toBeInTheDocument()
      expect(within(automaticCall).getByText('Second request')).toBeInTheDocument()
      expect(within(automaticCall).getByRole('button', { name: /Ausgeführt/ })).toBeInTheDocument()
    }
    await check()
    live.unmount()
    vi.mocked(getMessages).mockResolvedValueOnce([
      {
        ...reply,
        content: '',
        tool_calls: [
          { id: first.tool_call_id, tool: first.tool, call_index: 1, outcome: 'failed' },
          { id: first.tool_call_id, tool: first.tool, call_index: 2, outcome: 'succeeded' },
          { id: first.tool_call_id, tool: first.tool, call_index: 3, outcome: 'succeeded', source: 'prior_action' },
        ],
        metadata: {
          read_status: 'none',
          confirmations: [
            { ...manual, status: 'confirmed' },
            { ...automatic, status: 'confirmed', source: 'auto_single' },
          ],
        },
      },
    ])
    renderPage()
    await check()
  })

  it('keeps a preview separate from a declined external read', async () => {
    const read = { tool: 'geocode_place', tool_call_id: 'lookup', call_index: 2 }
    const code_text = 'I left the requested data unchecked because you declined the query.'
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        sseResponse([
          {
            type: 'chat.tool_result',
            call_index: 1,
            tool: 'preview',
            preview_only: true,
            outcome: 'succeeded',
            summary: 'planned change',
          },
          { type: 'chat.tool_call', ...read },
          { type: 'chat.tool_confirm_request', ...read, summary: 'Lookup?' },
          { type: 'chat.tool_declined', ...read, reason: 'user' },
          { type: 'chat.tool_result', ...read, outcome: 'declined', reason_code: 'declined' },
          { type: 'chat.chunk', delta: code_text },
          { type: 'chat.done', read_status: 'failed', code: 'read_declined', code_text },
        ]),
      ),
    )
    renderPage()
    await sendMessage()
    expect(await screen.findByText(/Du hast die Abfrage abgelehnt/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /geocode_place.*Abgelehnt/ })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: /preview.*Vorschau/ }))
    expect(screen.getByText('planned change')).toBeInTheDocument()
    expect(screen.queryByText(code_text)).not.toBeInTheDocument()
  })

  it('preserves the preface and appends the translated runtime question once', async () => {
    const question = 'Create item?'
    const metadata = { code: 'create_missing_object', params: { object: 'tag' } }
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        sseResponse([
          { type: 'chat.chunk', delta: 'Ein Eintrag fehlt.' },
          { type: 'chat.user_question', question, ...metadata },
        ]),
      ),
    )
    async function check() {
      const text = await screen.findByText('Ein Eintrag fehlt.')
      const prompt = screen.getByText('Dieser Eintrag (Tag) existiert noch nicht. Soll ich ihn anlegen?')
      expect(text.nextElementSibling).toBe(prompt)
      expect(screen.queryByText(question)).not.toBeInTheDocument()
    }
    const live = renderPage()
    await sendMessage()
    await check()
    live.unmount()
    vi.mocked(getMessages).mockResolvedValueOnce([
      { ...reply, content: 'Ein Eintrag fehlt.\n\n' + question, metadata: { ...metadata, code_text: question } },
    ])
    renderPage()
    await check()
  })

  it('leaves old histories and non-matching or absent suffixes untouched', async () => {
    vi.mocked(getMessages).mockResolvedValueOnce([
      {
        ...reply,
        content: 'Old reply',
        tool_calls: [
          { tool: 'run_sql', id: 'same', result: '{"outcome":"succeeded"}' },
          { tool: 'run_sql', id: 'same', result: '[]' },
        ],
      },
      {
        ...reply,
        id: 'm2',
        content: 'Keep this text.',
        metadata: { code: 'read_failed', code_text: 'Different text.' },
      },
      { ...reply, id: 'm3', content: 'Keep this too.', metadata: { code: 'read_failed' } },
    ])
    renderPage()
    expect(await screen.findByText('Old reply')).toBeInTheDocument()
    expect(screen.getAllByRole('button', { name: 'run_sql' })).toHaveLength(2)
    expect(screen.getByText('Keep this text.')).toBeInTheDocument()
    expect(screen.getByText('Keep this too.')).toBeInTheDocument()
    expect(screen.queryByText('Kein neuer Datenabruf')).not.toBeInTheDocument()
  })

  it('shows auxiliary reads without a global success claim', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        sseResponse([
          { type: 'chat.tool_result', tool: 'find_gear', call_index: 1, outcome: 'succeeded', summary: '[]' },
          { type: 'chat.done', read_status: 'none', auxiliary_read: true },
        ]),
      ),
    )
    renderPage()
    await sendMessage()
    expect(await screen.findByText('Nur Hilfsabfragen')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /find_gear.*Ausgeführt/ })).toBeInTheDocument()
  })

  it.each([
    [204, true, 'Bestätigt'],
    [204, false, 'Abgelehnt'],
    [202, true, 'Entscheidung unbekannt'],
  ] as const)('uses only HTTP 204 as evidence after stream closure (%s, %s)', async (status, confirmed, expected) => {
    const stream = createDeferredSSE()
    const reply = deferred<Response>()
    const send = vi.fn().mockResolvedValueOnce(stream.response).mockReturnValueOnce(reply.promise)
    vi.stubGlobal('fetch', send)
    renderPage()
    await sendMessage()
    const card = {
      type: 'chat.tool_confirm_request',
      tool: 'rename_activity',
      call_index: 1,
      tool_call_id: 'same',
      confirmation_id: '11111111-2222-4333-8444-555555555555',
      expires_at_iso: new Date(Date.now() + 60_000).toISOString(),
      summary: 'Rename?',
    }
    stream.emit(card)
    const dialog = await screen.findByRole('alertdialog')
    if (confirmed) fireEvent.click(within(dialog).getByRole('button', { name: 'Bestätigen' }))
    else fireEvent.keyDown(dialog, { key: 'Escape' })
    expect(JSON.parse(send.mock.calls[1][1].body)).toEqual({
      tool_call_id: 'same',
      confirmation_id: card.confirmation_id,
      confirmed,
    })
    stream.close()
    expect(await screen.findByText('Entscheidung unbekannt')).toBeInTheDocument()
    await act(async () => reply.resolve(new Response(null, { status })))
    expect(await screen.findByText(expected)).toBeInTheDocument()
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
    expect(send).toHaveBeenCalledTimes(2)
  })

  it.each([204, 500])('keeps the streamed decision when HTTP %s arrives later', async status => {
    const stream = createDeferredSSE()
    const reply = deferred<Response>()
    vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(stream.response).mockReturnValueOnce(reply.promise))
    renderPage()
    await sendMessage()
    const card = {
      tool: 'rename_activity',
      call_index: 1,
      tool_call_id: 'same',
      confirmation_id: '11111111-2222-4333-8444-555555555555',
      expires_at_iso: new Date(Date.now() + 60_000).toISOString(),
    }
    stream.emit({ ...card, type: 'chat.tool_confirm_request' })
    fireEvent.click(await screen.findByRole('button', { name: 'Bestätigen' }))
    stream.emit({ ...card, type: 'chat.tool_confirmed' })
    expect(await screen.findByText('Bestätigt')).toBeInTheDocument()
    await act(async () => reply.resolve(new Response(null, { status })))
    expect(screen.getAllByText('Bestätigt')).toHaveLength(1)
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
    stream.close()
  })

  it('closes the matching card on a final tool result and accepts late evidence', async () => {
    const stream = createDeferredSSE()
    const reply = deferred<Response>()
    vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(stream.response).mockReturnValueOnce(reply.promise))
    renderPage()
    await sendMessage()
    const call = { tool: 'rename_activity', call_index: 1, tool_call_id: 'same' }
    stream.emit({ ...call, type: 'chat.tool_call' })
    stream.emit({
      ...call,
      type: 'chat.tool_confirm_request',
      confirmation_id: '11111111-2222-4333-8444-555555555555',
      expires_at_iso: new Date(Date.now() + 60_000).toISOString(),
    })
    stream.emit({ ...call, type: 'chat.tool_result', call_index: 2, outcome: 'unknown', reason_code: 'in_progress' })
    expect(await screen.findByRole('button', { name: /In Bearbeitung/ })).toBeInTheDocument()
    fireEvent.click(await screen.findByRole('button', { name: 'Bestätigen' }))
    stream.emit({ ...call, type: 'chat.tool_result', outcome: 'unknown' })
    expect(await screen.findByText('Entscheidung unbekannt')).toBeInTheDocument()
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
    await act(async () => reply.resolve(new Response(null, { status: 204 })))
    expect(await screen.findByText('Bestätigt')).toBeInTheDocument()
    stream.close()
  })

  it('keeps a late HTTP decision on the old card while another waits', async () => {
    const stream = createDeferredSSE()
    const reply = deferred<Response>()
    const send = vi.fn().mockResolvedValueOnce(stream.response).mockReturnValueOnce(reply.promise)
    vi.stubGlobal('fetch', send)
    renderPage()
    await sendMessage()
    const card = {
      type: 'chat.tool_confirm_request',
      tool: 'rename_activity',
      tool_call_id: 'same',
      call_index: 1,
      confirmation_id: '11111111-2222-4333-8444-555555555555',
      expires_at_iso: new Date(Date.now() + 60_000).toISOString(),
      summary: 'First',
    }
    stream.emit(card)
    fireEvent.click(await screen.findByRole('button', { name: 'Bestätigen' }))
    stream.emit({ ...card, call_index: 2, confirmation_id: '11111111-2222-4333-8444-666666666666', summary: 'Second' })
    const next = await screen.findByRole('alertdialog', { name: 'Second' })
    await act(async () => reply.resolve(new Response(null, { status: 204 })))
    stream.emit({ ...card, type: 'chat.tool_confirmed' })
    expect(await screen.findByText('Bestätigt')).toBeInTheDocument()
    expect(within(next).getByRole('button', { name: 'Bestätigen' })).toBeEnabled()
    stream.close()
    expect(await screen.findByText('Entscheidung unbekannt')).toBeInTheDocument()
    expect(screen.getAllByText('Bestätigt')).toHaveLength(1)
  })

  it('closes a pending approval when the stream ends without an outcome', async () => {
    const call = { call_index: 1, tool_call_id: 'pending', tool: 'rename_activity' }
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        sseResponse([
          { type: 'chat.tool_call', ...call },
          {
            type: 'chat.tool_confirm_request',
            ...call,
            summary: 'Rename?',
            expires_at_iso: new Date(Date.now() + 60_000).toISOString(),
          },
        ]),
      ),
    )
    renderPage()
    await sendMessage()
    expect(await screen.findByText('Entscheidung unbekannt')).toBeInTheDocument()
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: /rename_activity.*Ausgang unbekannt/ })).toBeInTheDocument()
  })

  it('leaves a call interrupted by a provider error unresolved', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        sseResponse([
          { type: 'chat.tool_call', call_index: 1, tool: 'run_sql' },
          { type: 'chat.error', code: 'rate_limited', error: 'Rate limited' },
        ]),
      ),
    )
    renderPage()
    await sendMessage()
    expect(await screen.findByText('(Fehler)')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /run_sql.*Ausgang unbekannt/ })).toBeInTheDocument()
    expect(screen.queryByText('Ich konnte die Daten gerade nicht prüfen.')).not.toBeInTheDocument()
  })

  it('renders chat.user_question and finishes the streaming state', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        sseResponse([
          { type: 'chat.thinking', step: 'Prüfe Änderung' },
          {
            type: 'chat.user_question',
            tool_call_id: 'call-1',
            tool: 'create_tag',
            question: "Der Tag 'Intervalle' existiert noch nicht. Soll ich ihn anlegen?",
          },
        ]),
      ),
    )

    renderPage()
    await sendMessage()

    expect(
      await screen.findByText("Der Tag 'Intervalle' existiert noch nicht. Soll ich ihn anlegen?"),
    ).toBeInTheDocument()
    await waitFor(() => {
      expect(screen.getByPlaceholderText('Frag mich etwas…')).toBeEnabled()
    })
  })

  it.each([
    ['the server rejects the message', async () => new Response('slow down', { status: 429 })],
    [
      'the connection fails',
      async (): Promise<Response> => {
        throw new TypeError('Failed to fetch')
      },
    ],
  ])('puts the message back into the input when %s', async (_case, send) => {
    vi.stubGlobal('fetch', vi.fn(send))

    renderPage()
    await screen.findByText('Chat 1')
    await sendMessage('A long question')

    await waitFor(() => expect(screen.getByPlaceholderText('Frag mich etwas…')).toHaveValue('A long question'))
  })

  it('keeps newly typed text when the older message fails', async () => {
    vi.mocked(listSessions).mockResolvedValue([])
    let fail!: (reason: Error) => void
    vi.mocked(createSession).mockReturnValue(
      new Promise((_resolve, reject) => {
        fail = reject
      }),
    )

    renderPage()
    await sendMessage('First question')
    const input = screen.getByPlaceholderText('Frag mich etwas…')
    expect(input).toHaveValue('')
    fireEvent.change(input, { target: { value: 'Second question' } })
    await act(async () => fail(new Error('offline')))

    expect(input).toHaveValue('Second question')
  })

  it('keeps streamed messages when the first session is auto-created', async () => {
    vi.mocked(listSessions).mockResolvedValue([])
    vi.mocked(createSession).mockResolvedValue({
      id: 'session-new',
      title: 'Neu',
      created_at: '2026-05-13T10:00:00Z',
      updated_at: '2026-05-13T10:00:00Z',
    })
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        sseResponse([
          {
            type: 'chat.user_question',
            tool_call_id: 'call-1',
            tool: 'create_tag',
            question: 'Soll ich den Tag anlegen?',
          },
        ]),
      ),
    )

    renderPage()
    await sendMessage()

    expect(await screen.findByText('Soll ich den Tag anlegen?')).toBeInTheDocument()
  })

  it('reads the write-trust state of an auto-created session once, after the stream', async () => {
    vi.mocked(listSessions).mockResolvedValue([])
    vi.mocked(createSession).mockResolvedValue({
      id: 'session-new',
      title: 'Neu',
      created_at: '2026-05-13T10:00:00Z',
      updated_at: '2026-05-13T10:00:00Z',
    })
    vi.mocked(getChatWriteTrust)
      .mockReset()
      .mockResolvedValue({
        active_model_label: 'model-a',
        active_identity_hash: 'a'.repeat(64),
        level: 'ask',
        effective_level: 'ask',
        inactive_reason: null,
        max_level: 'auto_single',
        auto_all_available: false,
        session: { session_id: 'session-new', auto_confirm_single: false, foreign_content: false },
        models: [],
      })
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => {
        // Network latency: the switch to the new session renders first.
        await new Promise(resolve => setTimeout(resolve, 50))
        return sseResponse([{ type: 'chat.chunk', delta: 'Fertig' }, { type: 'chat.done' }])
      }),
    )

    renderPage()
    await sendMessage()

    await waitFor(() => expect(getChatWriteTrust).toHaveBeenCalledWith('session-new'))
    await waitFor(() => expect(screen.queryByText('Fertig')).toBeInTheDocument())
    expect(getChatWriteTrust).toHaveBeenCalledTimes(1)
  })

  it('shows loaded tools as a compact expandable summary', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        sseResponse([
          {
            type: 'chat.tools_loaded',
            tools: ['query_segments', 'resolve_entity'],
            reason: 'budget',
            mode: 'full',
          },
          { type: 'chat.chunk', delta: 'Fertig.' },
          { type: 'chat.done' },
        ]),
      ),
    )

    renderPage()
    await sendMessage('Existiert ein Segment mit einem frei gewaehlten Testnamen?')

    const summary = await screen.findByRole('button', { name: /Tools: 2 geladen/i })
    expect(summary).toBeInTheDocument()
    expect(screen.queryByText(/query_segments, resolve_entity/)).not.toBeInTheDocument()
    fireEvent.click(summary)
    expect(screen.getByText(/query_segments/)).toBeInTheDocument()
  })

  it('shows mode, origin and displaced tools only after expanding the summary', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        sseResponse([
          {
            type: 'chat.tools_loaded',
            tools: ['load_tools', 'resolve_entity', 'find_gear', 'query_segments', 'rename_activity', 'query_bikes'],
            mode: 'index',
            preselected_from: {
              resolve_entity: 'core',
              find_gear: 'previous_turn',
              query_segments: 'core_fill',
              rename_activity: 'follow_up',
              query_bikes: 'entity',
            },
            evicted: ['query_records'],
            reason: 'budget',
          },
          { type: 'chat.chunk', delta: 'Fertig.' },
          { type: 'chat.done' },
        ]),
      ),
    )

    renderPage()
    await sendMessage('Welche Ausruestung nutze ich?')

    const summary = await screen.findByRole('button', { name: /Tools: 5 geladen/i })
    expect(screen.queryByText('Verdrängt')).not.toBeInTheDocument()
    fireEvent.click(summary)
    expect(screen.getByText('Verzeichnis, bei Bedarf nachgeladen')).toBeInTheDocument()
    expect(screen.getByText(/Immer dabei/)).toBeInTheDocument()
    expect(screen.getByText(/Aus der vorigen Antwort/)).toBeInTheDocument()
    expect(screen.getByText(/Vorab geladen/)).toBeInTheDocument()
    expect(screen.getByText(/Für eine Änderung im Anschluss/)).toBeInTheDocument()
    expect(screen.getByText(/Passend zum gefundenen Objekt/)).toBeInTheDocument()
    expect(screen.queryByText(/follow_up|\bentity\b/)).not.toBeInTheDocument()
    expect(screen.getByText('Kontextbudget')).toBeInTheDocument()
    expect(screen.getByText('query_records')).toBeInTheDocument()
    expect(screen.queryByText(/load_tools/)).not.toBeInTheDocument()
    expect(screen.queryByText(/passte nicht ins Kontextfenster/)).not.toBeInTheDocument()
  })

  it('warns when the chosen tool provision did not fit the context window', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        sseResponse([
          {
            type: 'chat.tools_loaded',
            tools: ['resolve_entity'],
            mode: 'domains',
            reason: 'full_did_not_fit',
          },
          { type: 'chat.chunk', delta: 'Fertig.' },
          { type: 'chat.done' },
        ]),
      ),
    )

    renderPage()
    await sendMessage('Hallo')

    fireEvent.click(await screen.findByRole('button', { name: /Tools: 1 geladen/i }))
    expect(screen.getByText(/passte nicht ins Kontextfenster/)).toBeInTheDocument()
    expect(screen.getByText('Bereiche, bei Bedarf nachgeladen')).toBeInTheDocument()
  })

  it('uses the last tools_loaded event of a reply', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        sseResponse([
          { type: 'chat.tools_loaded', tools: ['load_tools', 'resolve_entity'], mode: 'index' },
          {
            type: 'chat.tools_loaded',
            tools: ['load_tools', 'resolve_entity', 'find_gear'],
            mode: 'index',
            preselected_from: { find_gear: 'load_tools' },
          },
          { type: 'chat.chunk', delta: 'Fertig.' },
          { type: 'chat.done' },
        ]),
      ),
    )

    renderPage()
    await sendMessage('Hallo')

    const summary = await screen.findByRole('button', { name: /Tools: 2 geladen/i })
    fireEvent.click(summary)
    expect(screen.getByText(/find_gear/)).toBeInTheDocument()
    expect(screen.getByText(/Nachgeladen/)).toBeInTheDocument()
  })

  it('updates visible status when the stream sends progress events', async () => {
    const deferredStream = createDeferredSSE()
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => deferredStream.response),
    )

    renderPage()
    await sendMessage('Analysiere meine letzte Aktivitaet')
    await waitFor(() => {
      expect(fetch).toHaveBeenCalled()
    })

    deferredStream.emit({ type: 'chat.progress', step: 'model_wait', delta: 'Lokales Modell arbeitet noch' })
    expect(await screen.findByText(/Lokales Modell arbeitet noch/)).toBeInTheDocument()
    deferredStream.emit({ type: 'chat.chunk', delta: 'Fertig.' })
    deferredStream.emit({ type: 'chat.done' })
    deferredStream.close()
    expect(await screen.findByText('Fertig.')).toBeInTheDocument()
  })

  it('keeps an inline error message and toast when an accepted stream fails', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        sseResponse([
          { type: 'chat.error', error: 'Zeitlimit erreicht. Bitte versuche es mit einer kleineren Anfrage.' },
        ]),
      ),
    )

    renderPage()
    await sendMessage('Analysiere sehr viel')

    expect(await screen.findByText('(Fehler)')).toBeInTheDocument()
    expect(screen.getAllByText(/Zeitlimit erreicht/).length).toBeGreaterThan(0)
    expect(screen.getByText('Assistant-Fehler')).toBeInTheDocument()
  })

  it('preserves an active newly-created session when the initial list resolves later', async () => {
    const initialList = deferred<typeof sessions>()
    vi.mocked(listSessions).mockReturnValue(initialList.promise)
    vi.mocked(createSession).mockResolvedValue({
      id: 'session-new',
      title: 'Neu',
      created_at: '2026-05-13T10:00:00Z',
      updated_at: '2026-05-13T10:00:00Z',
    })

    renderPage()
    fireEvent.click(screen.getByRole('button', { name: 'Neu' }))

    await waitFor(() => {
      expect(createSession).toHaveBeenCalled()
    })

    initialList.resolve(sessions)

    await waitFor(() => {
      expect(getMessages).toHaveBeenCalledWith('session-new')
    })
    expect(getMessages).not.toHaveBeenCalledWith('session-1')
  })

  it('allows session switching while a stream is active', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => pendingSseResponse()),
    )

    renderPage()
    await screen.findByRole('button', { name: /Chat 1/i })
    await sendMessage()

    await waitFor(() => {
      expect(screen.getByTitle('Antwort abbrechen')).toBeInTheDocument()
    })
    expect(screen.getByRole('button', { name: 'Neu' })).toBeEnabled()
    fireEvent.click(screen.getByRole('button', { name: /Chat 1/i }))
    fireEvent.click(await screen.findByText('Chat 2'))

    await waitFor(() => {
      expect(getMessages).toHaveBeenCalledWith('session-2')
    })
  })

  it('removes the optimistic user message when sending fails before persistence', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => new Response('rate limited', { status: 429 })),
    )

    renderPage()
    await sendMessage('nicht speichern')

    await waitFor(() => {
      expect(screen.queryByText('nicht speichern', { ignore: 'textarea' })).not.toBeInTheDocument()
    })
    expect(await screen.findByText('Zu viele Anfragen')).toBeInTheDocument()
  })

  it('removes the optimistic user message when token refresh fails', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => new Response('unauthorized', { status: 401 })),
    )
    vi.mocked(refreshToken).mockResolvedValueOnce(false)

    renderPage()
    await sendMessage('nicht speichern')

    await waitFor(() => {
      expect(screen.queryByText('nicht speichern', { ignore: 'textarea' })).not.toBeInTheDocument()
    })
    expect(clearToken).toHaveBeenCalled()
    expect(redirectToLogin).toHaveBeenCalled()
  })

  it('clears a pending confirmation immediately when switching sessions after streaming', async () => {
    vi.mocked(getMessages).mockImplementation((sessionId: string) => {
      if (sessionId === 'session-2') return new Promise<ChatMessage[]>(() => undefined)
      return Promise.resolve([])
    })
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        sseResponse([
          {
            type: 'chat.tool_confirm_request',
            tool_call_id: 'call-1',
            tool: 'create_gear',
            summary: 'Neues Gear anlegen?',
            expires_at_iso: new Date(Date.now() + 60_000).toISOString(),
          },
          { type: 'chat.done' },
        ]),
      ),
    )

    renderPage()
    await sendMessage()
    expect(await screen.findByText('Neues Gear anlegen?')).toBeInTheDocument()

    await waitFor(() => {
      expect(screen.getByRole('button', { name: /Chat 1/i })).toBeEnabled()
    })
    fireEvent.click(screen.getByRole('button', { name: /Chat 1/i }))
    fireEvent.click(screen.getByText('Chat 2'))

    await waitFor(() => {
      expect(screen.queryByText('Neues Gear anlegen?')).not.toBeInTheDocument()
    })
  })

  it('shows a visible notice when the answer stopped at the work-step limit', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        sseResponse([
          { type: 'chat.chunk', delta: 'Teilergebnis.' },
          { type: 'chat.done', stop_reason: 'hop_limit' },
        ]),
      ),
    )

    renderPage()
    await sendMessage()

    expect(await screen.findByText(/möglicherweise unvollständig/)).toBeInTheDocument()
  })

  it('shows no work-step notice when the answer completed normally', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        sseResponse([
          { type: 'chat.chunk', delta: 'Fertig.' },
          { type: 'chat.done', stop_reason: 'completed' },
        ]),
      ),
    )

    renderPage()
    await sendMessage()

    expect(await screen.findByText('Fertig.')).toBeInTheDocument()
    expect(screen.queryByText(/möglicherweise unvollständig/)).not.toBeInTheDocument()
  })

  it('shows the work-step notice for persisted messages with stop_reason hop_limit', async () => {
    vi.mocked(getMessages).mockResolvedValueOnce([
      {
        id: 'm-hop',
        session_id: 'session-1',
        role: 'assistant',
        content: 'Zwischenstand.',
        metadata: { stop_reason: 'hop_limit' },
        created_at: '2026-12-07T10:00:05Z',
      },
      {
        id: 'm-ok',
        session_id: 'session-1',
        role: 'assistant',
        content: 'Alles erledigt.',
        metadata: { stop_reason: 'completed' },
        created_at: '2026-12-07T10:01:00Z',
      },
    ])

    renderPage()

    expect(await screen.findByText('Zwischenstand.')).toBeInTheDocument()
    expect(screen.getAllByText(/möglicherweise unvollständig/)).toHaveLength(1)
  })

  it('rehydrates persisted tool calls, loaded tools, read-only confirmations, error badge, and last-hop context usage', async () => {
    vi.mocked(getMessages).mockResolvedValueOnce([
      {
        id: 'm-user',
        session_id: 'session-1',
        role: 'user',
        content: 'Wie war das Wetter?',
        created_at: '2026-12-07T10:00:00Z',
      },
      {
        id: 'm-asst',
        session_id: 'session-1',
        role: 'assistant',
        content: 'Es war 14 °C und sonnig.',
        tool_calls: [{ id: 'tc-1', tool: 'query_weather_at_point_time', args: { lat: 47.1 }, result: '14 C' }],
        metadata: {
          loaded_tools: {
            names: ['load_tools', 'query_weather_at_point_time'],
            mode: 'index',
            preselected_from: { query_weather_at_point_time: 'previous_turn' },
            evicted: ['query_records'],
            reason: 'profile_setting_does_not_fit',
          },
          confirmations: [
            {
              tool_call_id: 'tc-1',
              tool: 'query_weather_at_point_time',
              summary: 'Live-Wetter abfragen?',
              preview: { kind: 'external_read', purpose: 'live_weather', provider: 'Open-Meteo' },
              status: 'confirmed',
            },
          ],
          usage: { prompt_tokens: 3000, completion_tokens: 500, total_tokens: 3500 },
          context_usage: { prompt_tokens: 1800, completion_tokens: 200, total_tokens: 2000 },
          hops: 2,
          context_window: 10000,
        },
        created_at: '2026-12-07T10:00:05Z',
      },
      {
        id: 'm-err',
        session_id: 'session-1',
        role: 'assistant',
        content: 'Zeitlimit überschritten.',
        is_error: true,
        metadata: {
          usage: { prompt_tokens: 100, completion_tokens: 0, total_tokens: 100 },
          context_window: 0,
        },
        created_at: '2026-12-07T10:01:00Z',
      },
    ])

    renderPage()

    expect(await screen.findByText('Es war 14 °C und sonnig.')).toBeInTheDocument()
    const toolsSummary = screen.getByRole('button', { name: /Tools: 1 geladen/i })
    fireEvent.click(toolsSummary)
    expect(screen.getByText(/Aus der vorigen Antwort/)).toBeInTheDocument()
    expect(screen.getByText('query_records')).toBeInTheDocument()
    expect(screen.getByText(/passte nicht ins Kontextfenster/)).toBeInTheDocument()
    expect(screen.getByText('Live-Wetter über externen Dienst abrufen?')).toBeInTheDocument()
    // Historical confirmation card must be read-only (no alertdialog, no confirm/cancel buttons).
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /bestätigen/i })).not.toBeInTheDocument()
    expect(screen.getByText('Bestätigt')).toBeInTheDocument()
    // Context bar shows last-hop 2.000/10.000 (20%) + secondary Gesamt: 3.500 tok.
    expect(screen.getByText(/2\.000\/10\.000 tok \(20%\)/)).toBeInTheDocument()
    expect(screen.getByText(/Gesamt: 3\.500 tok/)).toBeInTheDocument()
    // Persisted error renders localized error heading cleanly without NaN% on context_window=0.
    expect(screen.getByText('(Fehler)')).toBeInTheDocument()
    expect(screen.getByText('Zeitlimit überschritten.')).toBeInTheDocument()
    expect(screen.queryByText(/NaN%/)).not.toBeInTheDocument()
  })

  it('renders a live write confirmation from summary_params', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        sseResponse([
          {
            type: 'chat.tool_confirm_request',
            tool_call_id: 'call-1',
            tool: 'rename_activity',
            summary: "Rename activity 'Old' to 'New'",
            summary_params: { activity: 'Old', title: 'New' },
            expires_at_iso: new Date(Date.now() + 60_000).toISOString(),
          },
          { type: 'chat.done' },
        ]),
      ),
    )

    renderPage()
    await sendMessage()

    expect(await screen.findByText("Aktivität 'Old' in 'New' umbenennen")).toBeInTheDocument()
    expect(screen.queryByText("Rename activity 'Old' to 'New'")).not.toBeInTheDocument()
  })

  it('shows the English summary when a live confirmation has no summary_params', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        sseResponse([
          {
            type: 'chat.tool_confirm_request',
            tool_call_id: 'call-1',
            tool: 'rename_activity',
            summary: "Rename activity 'Old' to 'New'",
            expires_at_iso: new Date(Date.now() + 60_000).toISOString(),
          },
          { type: 'chat.done' },
        ]),
      ),
    )

    renderPage()
    await sendMessage()

    expect(await screen.findByText("Rename activity 'Old' to 'New'")).toBeInTheDocument()
  })

  it('renders persisted write confirmations from summary_params and falls back without them', async () => {
    vi.mocked(getMessages).mockResolvedValueOnce([
      {
        id: 'm-asst',
        session_id: 'session-1',
        role: 'assistant',
        content: 'Erledigt.',
        metadata: {
          confirmations: [
            {
              tool_call_id: 'tc-1',
              tool: 'start_recompute_activities',
              summary: 'Recompute 5 activities',
              summary_params: { count: 5 },
              status: 'confirmed',
            },
            {
              tool_call_id: 'tc-2',
              tool: 'retire_gear',
              summary: 'Retire gear Old Bike',
              status: 'declined',
            },
          ],
        },
        created_at: '2026-12-07T10:00:05Z',
      },
    ])

    renderPage()

    expect(await screen.findByText('5 Aktivitäten neu berechnen')).toBeInTheDocument()
    expect(screen.getByText('Retire gear Old Bike')).toBeInTheDocument()
  })

  it('renders chat.error from its code and retry_after_s', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        sseResponse([
          {
            type: 'chat.error',
            error: 'Rate limited',
            code: 'rate_limited',
            params: { retry_after_s: 12 },
          },
        ]),
      ),
    )

    renderPage()
    await sendMessage('Analysiere sehr viel')

    expect((await screen.findAllByText(/Bitte versuche es in 12 s noch einmal/)).length).toBeGreaterThan(0)
    expect(screen.queryByText('Rate limited')).not.toBeInTheDocument()
  })

  it('falls back to the error text when chat.error carries no code', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => sseResponse([{ type: 'chat.error', error: 'Plain failure text' }])),
    )

    renderPage()
    await sendMessage()

    expect((await screen.findAllByText('Plain failure text')).length).toBeGreaterThan(0)
  })

  it('renders chat.thinking hop codes with their parameters', async () => {
    const deferredStream = createDeferredSSE()
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => deferredStream.response),
    )

    renderPage()
    await sendMessage()
    await waitFor(() => {
      expect(fetch).toHaveBeenCalled()
    })

    deferredStream.emit({ type: 'chat.thinking', step: 'Step 2/8...', code: 'hop', params: { n: 2, max: 8 } })
    expect(await screen.findByText(/Schritt 2\/8/)).toBeInTheDocument()
    expect(screen.queryByText(/Step 2/)).not.toBeInTheDocument()
    deferredStream.emit({ type: 'chat.done' })
    deferredStream.close()
  })

  it('renders persisted error messages from metadata.code', async () => {
    vi.mocked(getMessages).mockResolvedValueOnce([
      {
        id: 'm-err-code',
        session_id: 'session-1',
        role: 'assistant',
        content: 'Rate limited',
        is_error: true,
        metadata: { code: 'rate_limited', params: { retry_after_s: 30 } },
        created_at: '2026-12-07T10:01:00Z',
      },
    ])

    renderPage()

    expect(await screen.findByText(/Bitte versuche es in 30 s noch einmal/)).toBeInTheDocument()
    expect(screen.queryByText('Rate limited')).not.toBeInTheDocument()
  })

  it('keeps the partial answer and translates only the stored error text', async () => {
    vi.mocked(getMessages).mockResolvedValueOnce([
      {
        id: 'm-err-partial',
        session_id: 'session-1',
        role: 'assistant',
        content: 'Partial answer line\n\nModel request timed out',
        is_error: true,
        metadata: { code: 'timeout', code_text: 'Model request timed out' },
        created_at: '2026-12-07T10:01:00Z',
      },
    ])

    renderPage()

    expect(await screen.findByText(/Partial answer line/)).toBeInTheDocument()
    expect(screen.getByText(/Zeitlimit überschritten/)).toBeInTheDocument()
    expect(screen.queryByText(/Model request timed out/)).not.toBeInTheDocument()
  })

  it('re-renders coded errors and questions when the interface language changes', async () => {
    vi.mocked(getMessages).mockResolvedValue([
      {
        id: 'm-user',
        session_id: 'session-1',
        role: 'user',
        content: 'Hallo',
        created_at: '2026-12-07T10:00:00Z',
      },
      {
        id: 'm-err',
        session_id: 'session-1',
        role: 'assistant',
        content: 'Partial answer line\n\nChat is currently disabled.',
        is_error: true,
        metadata: { code: 'chat_disabled', code_text: '\n\nChat is currently disabled.' },
        created_at: '2026-12-07T10:00:05Z',
      },
    ] as ChatMessage[])

    renderPage()
    expect(await screen.findByText(/Der Chat ist derzeit deaktiviert\./)).toBeInTheDocument()

    await act(async () => {
      await i18n.changeLanguage('en')
    })
    expect(await screen.findByText(/Chat is currently disabled\./)).toBeInTheDocument()
    expect(screen.queryByText(/Der Chat ist derzeit deaktiviert/)).not.toBeInTheDocument()
    expect(screen.getByText(/Partial answer line/)).toBeInTheDocument()
    await act(async () => {
      await i18n.changeLanguage('de')
    })
  })

  it('re-renders a streamed coded error after a language switch', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        sseResponse([{ type: 'chat.error', code: 'chat_disabled', error: 'Chat is currently disabled.' }]),
      ),
    )
    renderPage()
    await sendMessage('Hallo')
    expect(await screen.findAllByText(/Der Chat ist derzeit deaktiviert\./)).not.toHaveLength(0)

    await act(async () => {
      await i18n.changeLanguage('en')
    })
    await waitFor(() => expect(screen.getAllByText(/Chat is currently disabled\./).length).toBeGreaterThan(0))
    await act(async () => {
      await i18n.changeLanguage('de')
    })
  })

  it('renders a live automatic confirmation as a card with its basis', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        sseResponse([
          {
            type: 'chat.tool_auto_confirmed',
            tool_call_id: 'call-1',
            tool: 'rename_activity',
            summary: "Rename activity 'Morning ride' to 'Evening ride'",
            summary_params: { activity: 'Morning ride', title: 'Evening ride' },
            preview: { name: 'Evening ride' },
            confirmation_source: 'auto_session',
          },
          { type: 'chat.done' },
        ]),
      ),
    )

    renderPage()
    await sendMessage()

    expect(await screen.findByText("Aktivität 'Morning ride' in 'Evening ride' umbenennen")).toBeInTheDocument()
    expect(screen.getByText(/Automatisch bestätigt/)).toBeInTheDocument()
    expect(screen.getByText(/Einstellung für diese Sitzung/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /bestätigen/i })).not.toBeInTheDocument()
  })

  it('renders persisted automatic confirmations like live ones', async () => {
    vi.mocked(getMessages).mockResolvedValueOnce([
      {
        id: 'm-asst',
        session_id: 'session-1',
        role: 'assistant',
        content: 'Erledigt.',
        metadata: {
          confirmations: [
            {
              tool_call_id: 'tc-1',
              tool: 'rename_activity',
              summary: "Rename activity 'Morning ride' to 'Evening ride'",
              summary_params: { activity: 'Morning ride', title: 'Evening ride' },
              status: 'confirmed',
              source: 'auto_single',
            },
            {
              tool_call_id: 'tc-2',
              tool: 'retire_gear',
              summary: 'Retire gear Old Bike',
              status: 'confirmed',
            },
          ],
        },
        created_at: '2026-12-07T10:00:05Z',
      },
    ])

    renderPage()

    expect(await screen.findByText("Aktivität 'Morning ride' in 'Evening ride' umbenennen")).toBeInTheDocument()
    expect(screen.getByText(/Stufe „Einzelne Änderungen automatisch“/)).toBeInTheDocument()
    // A user confirmation carries no source and keeps the plain card.
    expect(screen.getAllByText(/Automatisch bestätigt/)).toHaveLength(1)
  })

  it('offers the session checkbox and explanation from the confirm request', async () => {
    const stream = createDeferredSSE()
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => stream.response),
    )
    stream.emit({
      type: 'chat.tool_confirm_request',
      call_index: 1,
      confirmation_id: '11111111-2222-4333-8444-555555555555',
      tool_call_id: 'call-1',
      tool: 'rename_activity',
      summary: "Rename activity 'Old' to 'New'",
      summary_params: { activity: 'Old', title: 'New' },
      expires_at_iso: new Date(Date.now() + 60_000).toISOString(),
      auto_confirm_reason: 'foreign_content',
      session_auto_confirm_offer: true,
      model_identity_hash: 'a'.repeat(64),
    })
    renderPage()
    await sendMessage()

    expect(
      await screen.findByRole('checkbox', { name: /Einzelne Änderungen in dieser Sitzung ohne Nachfrage ausführen/ }),
    ).toBeInTheDocument()
    expect(screen.getByText(/Texte von Dritten gelesen/)).toBeInTheDocument()
  })

  it('shows an active session grant in the header and switches it off', async () => {
    const { setSessionWriteTrust } = await import('@/api/chat')
    const trust = (granted: boolean) => ({
      active_model_label: 'model-a',
      active_identity_hash: 'a'.repeat(64),
      level: 'ask' as const,
      effective_level: granted ? ('auto_single' as const) : ('ask' as const),
      inactive_reason: null,
      max_level: 'auto_single' as const,
      auto_all_available: false,
      session: { session_id: 'session-1', auto_confirm_single: granted, foreign_content: false },
      models: [],
    })
    vi.mocked(getChatWriteTrust).mockReset().mockResolvedValue(trust(true))
    vi.mocked(setSessionWriteTrust).mockResolvedValue(trust(false))

    renderPage()

    expect(await screen.findByText('Einzelne Änderungen in dieser Sitzung ohne Nachfrage')).toBeInTheDocument()
    expect(getChatWriteTrust).toHaveBeenCalledWith('session-1')

    fireEvent.click(screen.getByRole('button', { name: 'Ausschalten' }))

    await waitFor(() =>
      expect(screen.queryByText('Einzelne Änderungen in dieser Sitzung ohne Nachfrage')).not.toBeInTheDocument(),
    )
    expect(setSessionWriteTrust).toHaveBeenCalledWith('session-1', false)
  })

  it('sends the model hash from the confirm request with the session checkbox, without reading the state', async () => {
    const { setSessionWriteTrust } = await import('@/api/chat')
    const trust = (granted: boolean) => ({
      active_model_label: 'model-a',
      active_identity_hash: 'a'.repeat(64),
      level: 'ask' as const,
      effective_level: granted ? ('auto_single' as const) : ('ask' as const),
      inactive_reason: null,
      max_level: 'auto_single' as const,
      auto_all_available: false,
      session: { session_id: 'session-1', auto_confirm_single: granted, foreign_content: false },
      models: [],
    })
    vi.mocked(getChatWriteTrust).mockReset().mockResolvedValue(trust(false))
    vi.mocked(setSessionWriteTrust).mockResolvedValue(trust(true))
    const stream = createDeferredSSE()
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => stream.response),
    )
    stream.emit({
      type: 'chat.tool_confirm_request',
      call_index: 1,
      confirmation_id: '11111111-2222-4333-8444-555555555555',
      tool_call_id: 'call-1',
      tool: 'rename_activity',
      summary: "Rename activity 'Old' to 'New'",
      summary_params: { activity: 'Old', title: 'New' },
      expires_at_iso: new Date(Date.now() + 60_000).toISOString(),
      session_auto_confirm_offer: true,
      // The model that asked differs from the one the page last read.
      model_identity_hash: 'c'.repeat(64),
    })
    renderPage()
    await sendMessage()
    const checkbox = await screen.findByRole('checkbox', {
      name: /Einzelne Änderungen in dieser Sitzung ohne Nachfrage ausführen/,
    })
    await waitFor(() => expect(getChatWriteTrust).toHaveBeenCalled())
    const reads = vi.mocked(getChatWriteTrust).mock.calls.length
    fireEvent.click(checkbox)

    await waitFor(() => expect(setSessionWriteTrust).toHaveBeenCalledWith('session-1', true, 'c'.repeat(64)))
    expect(getChatWriteTrust).toHaveBeenCalledTimes(reads)
  })

  it('offers no session checkbox when the confirm request names no model', async () => {
    const stream = createDeferredSSE()
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => stream.response),
    )
    stream.emit({
      type: 'chat.tool_confirm_request',
      call_index: 1,
      confirmation_id: '11111111-2222-4333-8444-555555555555',
      tool_call_id: 'call-1',
      tool: 'rename_activity',
      summary: "Rename activity 'Old' to 'New'",
      summary_params: { activity: 'Old', title: 'New' },
      expires_at_iso: new Date(Date.now() + 60_000).toISOString(),
      session_auto_confirm_offer: true,
    })
    renderPage()
    await sendMessage()

    expect(await screen.findByText("Aktivität 'Old' in 'New' umbenennen")).toBeInTheDocument()
    expect(screen.queryByRole('checkbox')).not.toBeInTheDocument()
  })
})
