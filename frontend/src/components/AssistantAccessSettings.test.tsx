import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { AgentRights, AgentRightsCatalog } from '@/api/agentAccess'
import AssistantAccessSettings from '@/components/AssistantAccessSettings'
import { ToastContainer } from '@/components/Toast'
import { ToastProvider } from '@/lib/toast'

const area = (id: string) => ({ id, kind: 'area' as const, default: true, available: true })
const tool = (name: string, requires_areas: string[], available = true) => ({
  name,
  area: requires_areas[0],
  requires_areas,
  destructive: false,
  available,
})

function testCatalog(): AgentRightsCatalog {
  return {
    read_scopes: [
      area('activities'),
      area('gear'),
      area('documents'),
      { id: 'documents_text', kind: 'option', parent: 'documents', default: false, available: true },
      area('planning'),
      { id: 'sql', kind: 'right', default: true, available: true },
    ],
    write_tools: [
      tool('rename_activity', ['activities']),
      tool('create_gear', ['gear']),
      tool('batch_set_activity_gear', ['gear', 'activities']),
      tool('create_routing_profile_variant', ['planning'], false),
    ],
  }
}

const RENAME = 'Aktivität umbenennen'
const CREATE_GEAR = 'Gear anlegen'
const BATCH_GEAR = 'Gear vielen Aktivitäten zuweisen'
const WRITE = 'AI-Agent darf Änderungen vorschlagen'

describe('AssistantAccessSettings', () => {
  let catalog: AgentRightsCatalog
  let stored: AgentRights
  let puts: AgentRights[]
  let failOn: string

  beforeEach(() => {
    catalog = testCatalog()
    stored = {
      read_scopes: ['activities', 'gear', 'documents', 'planning', 'sql'],
      write_enabled: true,
      allowed_write_tools: ['rename_activity', 'batch_set_activity_gear'],
    }
    puts = []
    failOn = ''
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const method = init?.method ?? 'GET'
        const url = String(input)
        if (failOn && `${method} ${url}`.includes(failOn)) return new Response('{}', { status: 500 })
        if (method === 'PUT') {
          stored = JSON.parse(init?.body as string)
          puts.push(stored)
        }
        const body = url.includes('rights-catalog') ? catalog : { kind: 'assistant', ...stored }
        return new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })
      }),
    )
  })

  afterEach(() => vi.unstubAllGlobals())

  function renderSettings() {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
    return render(
      <QueryClientProvider client={client}>
        <ToastProvider>
          <AssistantAccessSettings />
          <ToastContainer />
        </ToastProvider>
      </QueryClientProvider>,
    )
  }

  const save = async () => {
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await screen.findByText('Agent-Berechtigungen gespeichert')
  }

  it('shows a switch per scope and saves only on request', async () => {
    const { unmount } = renderSettings()
    const gear = await screen.findByRole('switch', { name: 'Ausrüstung' })
    expect(screen.getAllByRole('switch').map(item => item.getAttribute('aria-label'))).toEqual([
      'Aktivitäten',
      'Ausrüstung',
      'Dokumente',
      'Dokumenttext',
      'Routenplanung',
      'Freie Abfragen',
      WRITE,
    ])
    expect(screen.getByRole('switch', { name: 'Freie Abfragen' })).toHaveAccessibleDescription(/vom gewählten Modell/)
    expect(screen.getByRole('button', { name: 'Speichern' })).toBeDisabled()

    fireEvent.click(gear)
    fireEvent.click(screen.getByRole('switch', { name: 'Dokumenttext' }))
    expect(puts).toEqual([])
    await save()
    expect(puts).toEqual([
      {
        read_scopes: ['activities', 'documents', 'planning', 'sql', 'documents_text'],
        write_enabled: true,
        allowed_write_tools: ['rename_activity', 'batch_set_activity_gear'],
      },
    ])

    unmount()
    renderSettings()
    expect(await screen.findByRole('switch', { name: 'Ausrüstung' })).not.toBeChecked()
    expect(screen.getByRole('switch', { name: 'Dokumenttext' })).toBeChecked()
    expect(screen.getByRole('button', { name: 'Speichern' })).toBeDisabled()
  })

  it('offers document text only where it is available and its area is readable', async () => {
    stored.read_scopes.push('documents_text')
    const { unmount } = renderSettings()
    fireEvent.click(await screen.findByRole('switch', { name: 'Dokumente' }))
    const text = screen.getByRole('switch', { name: 'Dokumenttext' })
    expect(text).toBeDisabled()
    expect(text).toBeChecked()
    unmount()

    catalog.read_scopes[3].available = false
    renderSettings()
    await screen.findByRole('switch', { name: 'Dokumente' })
    expect(screen.queryByRole('switch', { name: 'Dokumenttext' })).not.toBeInTheDocument()
  })

  it('locks a tool while one of its areas is closed and keeps the selection', async () => {
    renderSettings()
    const batch = await screen.findByRole('checkbox', { name: BATCH_GEAR })
    expect(batch).toBeEnabled()

    fireEvent.click(screen.getByRole('switch', { name: 'Aktivitäten' }))
    expect(batch).toBeDisabled()
    expect(batch).toBeChecked()
    expect(batch).toHaveAccessibleDescription('Braucht Lesezugriff auf: Aktivitäten')
    expect(screen.getByRole('checkbox', { name: RENAME })).toBeDisabled()
    expect(screen.getByRole('checkbox', { name: CREATE_GEAR })).toBeEnabled()
    expect(within(screen.getByRole('group', { name: 'Ausrüstung' })).getByText('0/2')).toBeInTheDocument()

    // Selecting the group reaches only the tools that can work.
    fireEvent.click(screen.getByRole('button', { name: 'Alle auswählen: Ausrüstung' }))
    fireEvent.click(screen.getByRole('button', { name: 'Alle abwählen: Ausrüstung' }))
    await save()
    expect(puts[0].allowed_write_tools).toEqual(['rename_activity', 'batch_set_activity_gear'])
  })

  it('keeps the selected tools while changes are switched off', async () => {
    renderSettings()
    fireEvent.click(await screen.findByRole('switch', { name: WRITE }))
    const rename = screen.getByRole('checkbox', { name: RENAME })
    expect(rename).toBeDisabled()
    expect(rename).toBeChecked()
    await save()
    expect(puts[0]).toMatchObject({
      write_enabled: false,
      allowed_write_tools: ['rename_activity', 'batch_set_activity_gear'],
    })
  })

  it('selects single tools and whole groups', async () => {
    renderSettings()
    fireEvent.click(await screen.findByRole('checkbox', { name: RENAME }))
    fireEvent.click(screen.getByRole('button', { name: 'Alle auswählen: Ausrüstung' }))
    await save()
    expect(puts[0].allowed_write_tools).toEqual(['batch_set_activity_gear', 'create_gear'])
  })

  it('leaves out tools the installation cannot run', async () => {
    renderSettings()
    await screen.findByRole('checkbox', { name: RENAME })
    expect(screen.queryByRole('checkbox', { name: 'Routing-Profilvariante erstellen' })).not.toBeInTheDocument()
    expect(screen.queryByRole('group', { name: 'Routenplanung' })).not.toBeInTheDocument()
  })

  it('discards a draft', async () => {
    renderSettings()
    const gear = await screen.findByRole('switch', { name: 'Ausrüstung' })
    fireEvent.click(gear)
    fireEvent.click(screen.getByRole('button', { name: 'Abbrechen' }))
    expect(gear).toBeChecked()
    expect(screen.queryByRole('button', { name: 'Abbrechen' })).not.toBeInTheDocument()
  })

  it.each(['rights-catalog', 'accesses/assistant'])('shows no switches when %s fails to load', async path => {
    failOn = path
    renderSettings()
    expect(await screen.findByRole('alert')).toHaveTextContent('Agent-Berechtigungen konnten nicht geladen werden.')
    expect(screen.queryByRole('switch')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Speichern' })).not.toBeInTheDocument()
  })

  it('keeps the draft when saving fails', async () => {
    failOn = 'PUT'
    renderSettings()
    const gear = await screen.findByRole('switch', { name: 'Ausrüstung' })
    fireEvent.click(gear)
    fireEvent.click(screen.getByRole('button', { name: 'Speichern' }))
    await screen.findByText('Agent-Berechtigungen konnten nicht gespeichert werden')
    await waitFor(() => expect(screen.getByRole('button', { name: 'Speichern' })).toBeEnabled())
    expect(gear).not.toBeChecked()
  })
})
