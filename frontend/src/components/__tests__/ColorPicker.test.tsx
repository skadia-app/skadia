import { useState } from 'react'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, onTestFinished, vi } from 'vitest'
import { i18n } from '@/i18n/i18n'
import ColorPicker from '../ColorPicker'

function renderPicker(confirm = true) {
  const change = vi.fn()
  const save = vi.fn()
  const cancel = vi.fn()
  function Editor() {
    const [value, setValue] = useState('#123456')
    return (
      <ColorPicker
        value={value}
        onChange={hex => {
          change(hex)
          setValue(hex)
        }}
        onConfirm={confirm ? save : undefined}
        onCancel={cancel}
      />
    )
  }
  const { unmount } = render(<Editor />)
  const user = userEvent.setup()
  const swatch = screen.getByTitle('#123456')
  async function typeColor(color: string) {
    await user.click(swatch)
    const input = screen.getByRole('textbox')
    await user.clear(input)
    await user.type(input, color)
  }
  return { user, change, save, cancel, unmount, swatch, typeColor }
}

describe('ColorPicker', () => {
  it('discards a short hex draft on Escape without committing it on blur', async () => {
    const { user, change, swatch, typeColor } = renderPicker(false)
    await typeColor('#abc')
    await user.keyboard('{Escape}')
    expect(swatch).toHaveFocus()
    expect(change).not.toHaveBeenCalled()
  })

  it('keeps the focus while a color is picked, so that Escape closes only the picker', async () => {
    const { user, swatch } = renderPicker(false)
    const below = vi.fn()
    window.addEventListener('keydown', below)
    onTestFinished(() => window.removeEventListener('keydown', below))
    await user.click(swatch)
    const hue = screen.getByRole('textbox').previousElementSibling as HTMLElement
    hue.setPointerCapture = vi.fn()
    await user.click(hue)
    expect(swatch).toHaveFocus()
    await user.keyboard('{Escape}')
    expect(screen.queryByRole('textbox')).toBeNull()
    expect(below).not.toHaveBeenCalled()
  })

  it('opens the hex field with the keyboard and keeps Tab inside the picker until dismissal', async () => {
    const { user, swatch, change } = renderPicker(false)
    const below = vi.fn()
    window.addEventListener('keydown', below)
    onTestFinished(() => window.removeEventListener('keydown', below))
    swatch.focus()
    await user.keyboard('{Enter}')
    const input = screen.getByRole('textbox')
    expect(input).toHaveFocus()
    await user.clear(input)
    await user.keyboard('#abcdef')
    expect(change).toHaveBeenLastCalledWith('#ABCDEF')
    below.mockClear()
    await user.tab()
    expect(swatch).toHaveFocus()
    expect(screen.queryByRole('textbox')).toBeNull()
    expect(below).not.toHaveBeenCalled()
  })

  it('enters a pointer-opened picker with Tab and returns with Shift+Tab', async () => {
    const { user, swatch } = renderPicker(false)
    await user.click(swatch)
    expect(swatch).toHaveFocus()
    await user.tab()
    expect(screen.getByRole('textbox')).toHaveFocus()
    await user.tab({ shift: true })
    expect(swatch).toHaveFocus()
    expect(screen.queryByRole('textbox')).toBeNull()
  })

  it('can reach and activate save from the portalled hex field by keyboard', async () => {
    const { user, swatch, save } = renderPicker()
    swatch.focus()
    await user.keyboard('{Enter}')
    const input = screen.getByRole('textbox')
    expect(input).toHaveFocus()
    await user.clear(input)
    await user.keyboard('#abcdef')
    await user.tab()
    expect(screen.getByRole('button', { name: i18n.t('common.save') })).toHaveFocus()
    await user.keyboard('{Enter}')
    expect(save).toHaveBeenCalledExactlyOnceWith('#ABCDEF')
    expect(swatch).toHaveFocus()
    expect(screen.queryByRole('textbox')).toBeNull()
  })

  it('lets a controlled preview accept all six digits before saving', async () => {
    const { user, save, cancel, typeColor, unmount } = renderPicker()
    await typeColor('#abcdef')
    await user.click(screen.getByRole('button', { name: i18n.t('common.save') }))
    unmount()
    expect(save).toHaveBeenCalledExactlyOnceWith('#ABCDEF')
    expect(cancel).not.toHaveBeenCalled()
  })

  it('uses the adaptive accent button once a mixed color has a valid draft', async () => {
    const user = userEvent.setup()
    const onConfirm = vi.fn()
    render(<ColorPicker value="#123456" mixed onChange={vi.fn()} onConfirm={onConfirm} />)
    await user.click(screen.getByTitle('#123456'))
    const input = screen.getByRole('textbox')
    const button = screen.getByRole('button', { name: i18n.t('common.save') })
    expect(input).toHaveValue('')
    expect(button).toBeDisabled()
    await user.type(input, '#abcd')
    expect(button).toBeDisabled()
    await user.click(button)
    await user.keyboard('{Enter}')
    expect(onConfirm).not.toHaveBeenCalled()
    await user.clear(input)
    await user.type(input, '#abcdef')
    expect(button).toBeEnabled()
    await user.click(button)
    expect(onConfirm).toHaveBeenCalledExactlyOnceWith('#ABCDEF')
    // These are the shared accent theme's normal and hover foreground selectors.
    expect(button).toHaveClass('bg-accent-DEFAULT', 'hover:bg-accent-600')
    expect(button).not.toHaveClass('hover:opacity-90')
  })

  it('keeps the open draft when refreshed colors become mixed', async () => {
    const user = userEvent.setup()
    const props = { onChange: vi.fn(), onConfirm: vi.fn() }
    const { rerender } = render(<ColorPicker {...props} value="#123456" />)
    await user.click(screen.getByTitle('#123456'))
    const input = screen.getByRole('textbox')
    await user.clear(input)
    await user.type(input, '#abcd')
    rerender(<ColorPicker {...props} value="#888888" mixed />)
    expect(input).toHaveValue('#abcd')
    await user.keyboard('{Enter}')
    expect(props.onConfirm).not.toHaveBeenCalled()
    await user.keyboard('{Escape}')
    await user.click(screen.getByTitle('#888888'))
    expect(screen.getByRole('textbox')).toHaveValue('')
  })

  it.each(['#abc', 'abc'])('expands %s when submitted with Enter', async color => {
    const { user, change, save, swatch, typeColor } = renderPicker()
    await typeColor(color)
    await user.keyboard('{Enter}')
    expect(change).toHaveBeenCalledExactlyOnceWith('#AABBCC')
    expect(save).toHaveBeenCalledExactlyOnceWith('#AABBCC')
    expect(swatch).toHaveFocus()
  })

  it('never applies an intermediate shorthand color in immediate mode', async () => {
    const { user, change, typeColor } = renderPicker(false)
    await typeColor('#abcdef')
    expect(change).toHaveBeenCalledExactlyOnceWith('#ABCDEF')
    await user.clear(screen.getByRole('textbox'))
    await user.keyboard('#123')
    await user.click(document.body)
    expect(change).toHaveBeenLastCalledWith('#112233')
  })

  it.each(['Escape', 'swatch', 'unmount'])('discards the preview exactly once on %s', async action => {
    const { user, cancel, swatch, save, typeColor, unmount } = renderPicker()
    await typeColor('#ABCDEF')
    if (action === 'Escape') await user.keyboard('{Escape}')
    if (action === 'swatch') await user.click(swatch)
    unmount()
    expect(cancel).toHaveBeenCalledTimes(1)
    expect(save).not.toHaveBeenCalled()
  })
})
