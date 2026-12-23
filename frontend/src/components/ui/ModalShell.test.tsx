import '@testing-library/jest-dom/vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { createPortal } from 'react-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import { ModalShell } from './ModalShell'

function Dialog({
  step,
  onClose = () => {},
  labelledBy,
}: {
  step: 'start' | 'busy' | 'next'
  onClose?: () => void
  labelledBy?: string
}) {
  return (
    <ModalShell onClose={onClose} ariaLabelledBy={labelledBy}>
      <h2 id="shell-title">Synthetic title</h2>
      <button type="button">Close</button>
      {step === 'next' ? (
        <button key="next" type="button">
          Next
        </button>
      ) : (
        <button key="start" type="button" disabled={step === 'busy'}>
          Start
        </button>
      )}
    </ModalShell>
  )
}

const panel = () => screen.getByRole('dialog').querySelector('[tabindex="-1"]') as HTMLElement

beforeEach(async () => {
  await i18n.changeLanguage('en')
})

describe('ModalShell', () => {
  it('is named "Dialog" by default and by its title when ariaLabelledBy is given', () => {
    const { unmount } = render(<Dialog step="start" />)
    expect(screen.getByRole('dialog', { name: 'Dialog' })).toBeInTheDocument()
    unmount()
    render(<Dialog step="start" labelledBy="shell-title" />)
    expect(screen.getByRole('dialog', { name: 'Synthetic title' })).toBeInTheDocument()
  })

  it('keeps the focus in the panel when the focused button becomes disabled', async () => {
    const { rerender } = render(<Dialog step="start" />)
    screen.getByRole('button', { name: 'Start' }).focus()
    rerender(<Dialog step="busy" />)
    await waitFor(() => expect(panel()).toHaveFocus())
  })

  it('takes the focus back from the page behind it, but not from its own content elsewhere in the page', () => {
    const page = (open: boolean) => (
      <>
        <button type="button">Menu</button>
        {open && (
          <ModalShell onClose={() => {}}>
            <input aria-label="Name" />
            {createPortal(<input aria-label="Popover" />, document.body)}
          </ModalShell>
        )}
      </>
    )
    const { rerender } = render(page(false))
    const menu = screen.getByRole('button', { name: 'Menu' })
    menu.focus()
    rerender(page(true))
    menu.focus()
    expect(screen.getByRole('textbox', { name: 'Name' })).toHaveFocus()
    screen.getByRole('textbox', { name: 'Popover' }).focus()
    expect(screen.getByRole('textbox', { name: 'Popover' })).toHaveFocus()
    rerender(page(false))
    expect(menu).toHaveFocus()
  })

  it('leaves the focus with a menu that holds it until the menu closes', () => {
    render(
      <>
        <button type="button">Menu</button>
        <Dialog step="start" />
      </>,
    )
    const menu = screen.getByRole('button', { name: 'Menu' })
    const hold = (event: FocusEvent) => event.target !== menu && menu.focus()
    document.addEventListener('focusin', hold)
    menu.focus()
    document.removeEventListener('focusin', hold)
    expect(menu).toHaveFocus()
    screen.getByRole('button', { name: 'Start' }).focus()
    menu.focus()
    expect(screen.getByRole('button', { name: 'Start' })).toHaveFocus()
  })

  it('keeps the focus in the panel when the focused button is removed', async () => {
    const { rerender } = render(<Dialog step="start" />)
    screen.getByRole('button', { name: 'Start' }).focus()
    rerender(<Dialog step="next" />)
    await waitFor(() => expect(panel()).toHaveFocus())
  })

  it('Esc and the Tab trap keep working after the focus moved to the panel', async () => {
    const onClose = vi.fn()
    const { rerender } = render(<Dialog step="start" onClose={onClose} />)
    screen.getByRole('button', { name: 'Start' }).focus()
    rerender(<Dialog step="next" onClose={onClose} />)
    await waitFor(() => expect(panel()).toHaveFocus())

    fireEvent.keyDown(panel(), { key: 'Tab' })
    expect(screen.getByRole('button', { name: 'Close' })).toHaveFocus()
    panel().focus()
    fireEvent.keyDown(panel(), { key: 'Tab', shiftKey: true })
    expect(screen.getByRole('button', { name: 'Next' })).toHaveFocus()

    fireEvent.keyDown(document.activeElement as Element, { key: 'Escape' })
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('brings its own text colour for both themes, wherever it is rendered', () => {
    render(<Dialog step="start" />)
    expect(panel()).toHaveClass('text-neutral-900', 'dark:text-neutral-100')
  })

  it('leaves the focus alone while a modal opened on top of it has it', async () => {
    function Stacked({ step }: { step: 'start' | 'busy' }) {
      return (
        <>
          <Dialog step={step} />
          <ModalShell onClose={() => {}}>
            <button type="button">Confirm</button>
          </ModalShell>
        </>
      )
    }
    const { rerender } = render(<Stacked step="start" />)
    expect(screen.getByRole('button', { name: 'Confirm' })).toHaveFocus()
    rerender(<Stacked step="busy" />)
    await new Promise(resolve => setTimeout(resolve, 0))
    expect(screen.getByRole('button', { name: 'Confirm' })).toHaveFocus()
  })
})
