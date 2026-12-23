import { useState, type ChangeEvent, type KeyboardEvent } from 'react'

const VALUE_KEYS = new Set(['ArrowLeft', 'ArrowRight', 'ArrowUp', 'ArrowDown', 'PageUp', 'PageDown', 'Home', 'End'])

/**
 * Value of a range input that is reported once it is let go, not for every
 * position on the way. `value` is the position to show. A change of `current`
 * from outside replaces the held position.
 */
export function useSliderValue(current: number, onCommit: (value: number) => void) {
  const [held, setHeld] = useState<{ value: number; from: number } | null>(null)
  const value = held?.from === current ? held.value : current

  const commit = () => {
    if (!held) return
    setHeld(null)
    if (value !== current) onCommit(value)
  }

  return {
    value,
    handlers: {
      onChange: (e: ChangeEvent<HTMLInputElement>) => setHeld({ value: parseFloat(e.target.value), from: current }),
      onPointerUp: commit,
      onPointerCancel: commit,
      onBlur: commit,
      onKeyUp: (e: KeyboardEvent) => {
        if (VALUE_KEYS.has(e.key)) commit()
      },
    },
  }
}
