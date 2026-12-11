import '@testing-library/jest-dom/vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import ReprocessScopeModal from '@/components/activity/ReprocessScopeModal'
import { i18n } from '@/i18n/i18n'

const tr = (key: string) => i18n.t(key)

describe('ReprocessScopeModal', () => {
  it('is a modal dialog named by its title', () => {
    render(<ReprocessScopeModal onConfirm={() => {}} onClose={() => {}} isPending={false} />)
    const dialog = screen.getByRole('dialog', { name: tr('reprocessModal.selectDetailsTitle') })
    expect(dialog).toHaveAttribute('aria-modal', 'true')
  })

  it('moves the focus into the dialog and closes with Escape', () => {
    const onClose = vi.fn()
    render(<ReprocessScopeModal onConfirm={() => {}} onClose={onClose} isPending={false} />)
    expect(screen.getByRole('dialog')).toContainElement(document.activeElement as HTMLElement)
    fireEvent.keyDown(document.activeElement as HTMLElement, { key: 'Escape' })
    expect(onClose).toHaveBeenCalledTimes(1)
  })

  it('does not close on Escape while the reprocess request is pending', () => {
    const onClose = vi.fn()
    render(<ReprocessScopeModal onConfirm={() => {}} onClose={onClose} isPending />)
    fireEvent.keyDown(screen.getByRole('dialog').querySelector('[tabindex="-1"]') as HTMLElement, { key: 'Escape' })
    expect(onClose).not.toHaveBeenCalled()
  })

  it('confirms with the selected scope', () => {
    const onConfirm = vi.fn()
    render(<ReprocessScopeModal onConfirm={onConfirm} onClose={() => {}} isPending={false} />)
    fireEvent.click(screen.getByRole('button', { name: tr('reprocessModal.start') }))
    expect(onConfirm).toHaveBeenCalledTimes(1)
    expect(onConfirm.mock.calls[0][0].length).toBeGreaterThan(0)
  })
})
