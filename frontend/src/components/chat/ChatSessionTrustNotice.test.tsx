import '@testing-library/jest-dom'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import ChatSessionTrustNotice from './ChatSessionTrustNotice'
import type { ChatWriteTrust } from '@/api/chat'

function state(
  overrides: Partial<NonNullable<ChatWriteTrust['session']>> = {},
  maxLevel: ChatWriteTrust['max_level'] = 'auto_single',
): ChatWriteTrust {
  return {
    active_model_label: 'model-a',
    active_identity_hash: 'a'.repeat(64),
    level: 'ask',
    effective_level: 'auto_single',
    inactive_reason: null,
    max_level: maxLevel,
    auto_all_available: false,
    session: { session_id: 'session-1', auto_confirm_single: true, foreign_content: false, ...overrides },
    models: [],
  }
}

describe('ChatSessionTrustNotice', () => {
  it('renders nothing without an active session grant', () => {
    const { container, rerender } = render(
      <ChatSessionTrustNotice state={null} onDisable={vi.fn()} onError={vi.fn()} />,
    )
    expect(container).toBeEmptyDOMElement()

    rerender(
      <ChatSessionTrustNotice state={state({ auto_confirm_single: false })} onDisable={vi.fn()} onError={vi.fn()} />,
    )
    expect(container).toBeEmptyDOMElement()
  })

  it('shows the active grant and switches it off', async () => {
    const onDisable = vi.fn().mockResolvedValue(undefined)
    render(<ChatSessionTrustNotice state={state()} onDisable={onDisable} onError={vi.fn()} />)

    expect(screen.getByText('Einzelne Änderungen in dieser Sitzung ohne Nachfrage')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Ausschalten' }))

    await waitFor(() => expect(onDisable).toHaveBeenCalledTimes(1))
  })

  it('reports a failure to switch off', async () => {
    const onError = vi.fn()
    render(
      <ChatSessionTrustNotice
        state={state()}
        onDisable={vi.fn().mockRejectedValue(new Error('x'))}
        onError={onError}
      />,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Ausschalten' }))

    await waitFor(() => expect(onError).toHaveBeenCalledTimes(1))
  })

  it('says the grant is paused after third-party text was read', () => {
    render(<ChatSessionTrustNotice state={state({ foreign_content: true })} onDisable={vi.fn()} onError={vi.fn()} />)

    expect(screen.getByText(/pausiert: Texte von Dritten gelesen/)).toBeInTheDocument()
  })

  it('hides the grant when the instance limit is ask', () => {
    const { container } = render(
      <ChatSessionTrustNotice state={state({}, 'ask')} onDisable={vi.fn()} onError={vi.fn()} />,
    )
    expect(container).toBeEmptyDOMElement()
  })
})
