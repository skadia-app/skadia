import { act, render, screen, fireEvent } from '@testing-library/react'
import '@testing-library/jest-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ToastContainer } from '../Toast'
import { ToastProvider, useToast, type Toast } from '@/lib/toast'

function AddActionToast({ onAction }: { onAction: () => void }) {
  const { addToast } = useToast()
  return (
    <button
      type="button"
      onClick={() => {
        addToast({
          type: 'info',
          title: 'Migration verfügbar',
          message: 'Diese Route nutzt ein altes Profil-Format.',
          duration: 0,
          action: { label: 'Re-Migrieren', onClick: onAction },
        })
      }}
    >
      Toast anzeigen
    </button>
  )
}

describe('Toast action', () => {
  it('renders an action toast and closes it after action click', () => {
    const onAction = vi.fn()
    render(
      <ToastProvider>
        <AddActionToast onAction={onAction} />
        <ToastContainer />
      </ToastProvider>,
    )

    fireEvent.click(screen.getByRole('button', { name: 'Toast anzeigen' }))
    expect(screen.getByText('Migration verfügbar')).toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Re-Migrieren' }))

    expect(onAction).toHaveBeenCalledTimes(1)
    expect(screen.queryByText('Migration verfügbar')).not.toBeInTheDocument()
  })
})

function AddToast({ toast }: { toast: Omit<Toast, 'id'> }) {
  const { addToast } = useToast()
  return (
    <button type="button" onClick={() => addToast(toast)}>
      Add
    </button>
  )
}

describe('Toast timer', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  function showToast(duration?: number) {
    const view = render(
      <ToastProvider>
        <AddToast toast={{ type: 'info', title: 'Saved', duration }} />
        <ToastContainer />
      </ToastProvider>,
    )
    fireEvent.click(screen.getByRole('button', { name: 'Add' }))
    expect(screen.getByText('Saved')).toBeInTheDocument()
    return view
  }

  it.each([
    { duration: undefined, closesAfter: 4000 },
    { duration: 1500, closesAfter: 1500 },
  ])('closes a toast with duration $duration after $closesAfter ms', ({ duration, closesAfter }) => {
    showToast(duration)
    act(() => vi.advanceTimersByTime(closesAfter - 1))
    expect(screen.getByText('Saved')).toBeInTheDocument()
    act(() => vi.advanceTimersByTime(1))
    expect(screen.queryByText('Saved')).not.toBeInTheDocument()
  })

  it('keeps a toast with duration 0', () => {
    showToast(0)
    act(() => vi.advanceTimersByTime(60_000))
    expect(screen.getByText('Saved')).toBeInTheDocument()
  })

  it('gives each toast its own time', () => {
    showToast()
    act(() => vi.advanceTimersByTime(3000))
    fireEvent.click(screen.getByRole('button', { name: 'Add' }))
    act(() => vi.advanceTimersByTime(1000))
    expect(screen.getAllByText('Saved')).toHaveLength(1)
    act(() => vi.advanceTimersByTime(3000))
    expect(screen.queryByText('Saved')).not.toBeInTheDocument()
  })

  it('leaves no timer behind when the toast is closed', () => {
    showToast()
    fireEvent.click(screen.getByRole('button', { name: 'Schließen' }))
    expect(screen.queryByText('Saved')).not.toBeInTheDocument()
    expect(vi.getTimerCount()).toBe(0)
  })

  it('leaves no timer behind when the provider is unmounted', () => {
    showToast().unmount()
    expect(vi.getTimerCount()).toBe(0)
  })
})
