import '@testing-library/jest-dom'
import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import ChatToolAutoConfirmed from './ChatToolAutoConfirmed'
import type { ToolConfirmRequest } from './ChatToolConfirm'

vi.mock('@/providers/UserProvider', () => ({
  useUser: () => ({ locale: 'de', units: 'metric' }),
}))

function request(overrides: Partial<ToolConfirmRequest> = {}): ToolConfirmRequest {
  return {
    toolCallID: 'call-1',
    tool: 'rename_activity',
    summary: "Rename activity 'Morning ride' to 'Evening ride'",
    summaryParams: { activity: 'Morning ride', title: 'Evening ride' },
    preview: { name: 'Evening ride' },
    expiresAtISO: '',
    sessionID: 'session-1',
    status: 'confirmed',
    readOnly: true,
    source: 'auto_single',
    ...overrides,
  }
}

describe('ChatToolAutoConfirmed', () => {
  it('shows the translated summary and that the action ran automatically', () => {
    render(<ChatToolAutoConfirmed request={request()} />)

    expect(screen.getByText("Aktivität 'Morning ride' in 'Evening ride' umbenennen")).toBeInTheDocument()
    expect(screen.getByText(/Automatisch bestätigt/)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /bestätigen/i })).not.toBeInTheDocument()
  })

  it('names the basis for each automatic source', () => {
    const { rerender } = render(<ChatToolAutoConfirmed request={request({ source: 'auto_single' })} />)
    expect(screen.getByText(/Stufe „Einzelne Änderungen automatisch“/)).toBeInTheDocument()

    rerender(<ChatToolAutoConfirmed request={request({ source: 'auto_all' })} />)
    expect(screen.getByText(/Stufe „Alle Änderungen automatisch“/)).toBeInTheDocument()

    rerender(<ChatToolAutoConfirmed request={request({ source: 'auto_session' })} />)
    expect(screen.getByText(/Einstellung für diese Sitzung/)).toBeInTheDocument()
  })

  it('falls back to the English summary without parameters', () => {
    render(<ChatToolAutoConfirmed request={request({ summaryParams: undefined })} />)

    expect(screen.getByText("Rename activity 'Morning ride' to 'Evening ride'")).toBeInTheDocument()
  })

  it('expands and collapses the preview', () => {
    render(<ChatToolAutoConfirmed request={request()} />)

    expect(screen.queryByText(/Name: Evening ride/)).not.toBeInTheDocument()
    const toggle = screen.getByRole('button', { name: 'Vorschau anzeigen' })
    expect(toggle).toHaveAttribute('aria-expanded', 'false')

    fireEvent.click(toggle)
    expect(screen.getByText(/Name: Evening ride/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Vorschau ausblenden' })).toHaveAttribute('aria-expanded', 'true')

    fireEvent.click(screen.getByRole('button', { name: 'Vorschau ausblenden' }))
    expect(screen.queryByText(/Name: Evening ride/)).not.toBeInTheDocument()
  })
})
