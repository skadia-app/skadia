import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { I18nProvider } from '@/i18n/I18nProvider'
import { i18n } from '@/i18n/i18n'
import AdminAuditLogPage from './AdminAuditLogPage'

const mocks = vi.hoisted(() => ({ apiFetch: vi.fn() }))

vi.mock('@/lib/auth', async () => ({
  ...(await vi.importActual<typeof import('@/lib/auth')>('@/lib/auth')),
  apiFetch: mocks.apiFetch,
}))

function answer(status: number, body: unknown) {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
}

const emptyLog = { entries: [], total: 0, limit: 50, offset: 0 }

function renderPage() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const view = render(
    <I18nProvider>
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <AdminAuditLogPage />
        </MemoryRouter>
      </QueryClientProvider>
    </I18nProvider>,
  )
  return {
    from: view.container.querySelectorAll<HTMLInputElement>('input[type="datetime-local"]')[0]!,
    to: view.container.querySelectorAll<HTMLInputElement>('input[type="datetime-local"]')[1]!,
  }
}

function lastQuery() {
  const url = String(mocks.apiFetch.mock.lastCall?.[0])
  return new URL(url, 'http://localhost').searchParams
}

describe('AdminAuditLogPage filters', () => {
  beforeEach(async () => {
    vi.clearAllMocks()
    await i18n.changeLanguage('en')
    mocks.apiFetch.mockImplementation(async () => answer(200, emptyLog))
  })

  it('sends the chosen local times as instants with a time zone', async () => {
    const { from, to } = renderPage()
    fireEvent.change(from, { target: { value: '2026-03-01T08:30' } })
    fireEvent.change(to, { target: { value: '2026-07-01T17:45' } })

    await waitFor(() => expect(lastQuery().get('to')).not.toBeNull())
    // The values are times of the viewer's clock; RFC 3339 needs the zone.
    expect(lastQuery().get('from')).toBe(new Date(2026, 2, 1, 8, 30).toISOString())
    // The server includes the bound, which therefore covers the whole minute.
    expect(lastQuery().get('to')).toBe(new Date(2026, 6, 1, 17, 45, 59).toISOString().replace('.000Z', '.999999Z'))
    // Longer years are refused by the server.
    expect(from).toHaveAttribute('max', '9999-12-31T23:59')
    expect(to).toHaveAttribute('max', '9999-12-31T23:59')
  })

  it('starts on the first page again when a filter changes', async () => {
    mocks.apiFetch.mockImplementation(async () => answer(200, { ...emptyLog, total: 120 }))
    const { from, to } = renderPage()
    const next = () => screen.getByRole('button', { name: i18n.t('common.next') })
    const changes = [
      () => fireEvent.change(screen.getByRole('combobox'), { target: { value: 'login_success' } }),
      () => fireEvent.change(screen.getByRole('textbox'), { target: { value: 'u1' } }),
      () => fireEvent.change(from, { target: { value: '2026-03-01T08:30' } }),
      () => fireEvent.change(to, { target: { value: '2026-07-01T17:45' } }),
    ]

    for (const change of changes) {
      await waitFor(() => expect(next()).toBeEnabled())
      await userEvent.click(next())
      await waitFor(() => expect(lastQuery().get('offset')).toBe('50'))
      change()
      await waitFor(() => expect(lastQuery().get('offset')).toBe('0'))
    }
  })

  it('links back to the user administration', async () => {
    renderPage()

    expect(screen.getByRole('link', { name: `← ${i18n.t('settings.adminTabs.users')}` })).toHaveAttribute(
      'href',
      '/settings?tab=admin&section=users',
    )
    expect(await screen.findByText(i18n.t('adminAuditLog.empty'))).toBeInTheDocument()
  })

  it('shows a failed request as an error that can be retried, not as an empty log', async () => {
    mocks.apiFetch.mockImplementation(async () => answer(400, { error: 'invalid_from_timestamp' }))
    renderPage()

    expect(await screen.findByRole('alert')).toHaveTextContent(i18n.t('adminAuditLog.loadError'))
    // The table scrolls sideways on a phone and would cut off the retry button.
    expect(screen.getByRole('alert').closest('table')).toBeNull()
    expect(screen.queryByText(i18n.t('adminAuditLog.empty'))).not.toBeInTheDocument()
    expect(screen.queryByText(i18n.t('adminAuditLog.pagination.empty'))).not.toBeInTheDocument()

    mocks.apiFetch.mockImplementation(async () => answer(200, emptyLog))
    await userEvent.click(screen.getByRole('button', { name: i18n.t('common.retry') }))

    expect(await screen.findByText(i18n.t('adminAuditLog.empty'))).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })
})
