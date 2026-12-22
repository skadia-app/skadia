import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { UndoRedoButtons } from './UndoRedoButtons'

function setup(props: Partial<React.ComponentProps<typeof UndoRedoButtons>> = {}) {
  const onUndo = vi.fn()
  const onRedo = vi.fn()
  render(
    <UndoRedoButtons
      onUndo={onUndo}
      onRedo={onRedo}
      canUndo
      canRedo
      undoText="Undo: point moved"
      redoText="Redo: point deleted"
      {...props}
    />,
  )
  return {
    onUndo,
    onRedo,
    undoButton: screen.getByRole('button', { name: props.undoText ?? 'Undo: point moved' }),
    redoButton: screen.getByRole('button', { name: 'Redo: point deleted' }),
  }
}

describe('UndoRedoButtons', () => {
  it('names both buttons with the texts of the caller and calls it', async () => {
    const { onUndo, onRedo, undoButton, redoButton } = setup()
    expect(undoButton).toHaveAttribute('title', 'Undo: point moved')
    expect(redoButton).toHaveAttribute('title', 'Redo: point deleted')

    await userEvent.click(undoButton)
    expect(onUndo).toHaveBeenCalledTimes(1)
    expect(onRedo).not.toHaveBeenCalled()

    await userEvent.click(redoButton)
    expect(onRedo).toHaveBeenCalledTimes(1)
  })

  it('keeps an unavailable button visible and focusable without acting', async () => {
    const { onUndo, onRedo, undoButton, redoButton } = setup({ canUndo: false, undoText: 'Undo' })
    expect(undoButton).toHaveAttribute('aria-disabled', 'true')
    expect(redoButton).toHaveAttribute('aria-disabled', 'false')

    await userEvent.click(undoButton)
    await userEvent.keyboard('{Enter}')

    expect(undoButton).toHaveFocus()
    expect(onUndo).not.toHaveBeenCalled()
    expect(onRedo).not.toHaveBeenCalled()
  })
})
