import { type InputHTMLAttributes, type ReactNode, type SyntheticEvent, useRef, useState } from 'react'

type CommitSliderProps = Omit<
  InputHTMLAttributes<HTMLInputElement>,
  'type' | 'value' | 'defaultValue' | 'onChange' | 'children'
> & {
  /** The stored value. */
  value: number
  /** Stores a new value. The slider shows the stored one again afterwards, also when this fails. */
  onCommit: (value: number) => Promise<unknown>
  /** The number as it is read out, with its unit. */
  valueText?: (value: number) => string
  /** Lays out the slider and what belongs to it; `shown` is the number under the thumb. */
  children: (input: ReactNode, shown: number) => ReactNode
}

/**
 * A slider for a stored value: it stores a changed value on release, after
 * each key, when a screen reader has set it and when it is left.
 */
export function CommitSlider({ value, onCommit, valueText, children, ...inputProps }: CommitSliderProps) {
  const [draft, setDraft] = useState<number | null>(null)
  // The thumb was moved and that position is not handled yet.
  const moved = useRef(false)
  // The newest value on its way to the server.
  const sent = useRef<{ value: number } | null>(null)
  // A held key changes the value again and again; its release stores it.
  const keyHeld = useRef(false)

  function commit(input: HTMLInputElement) {
    if (!moved.current) return
    moved.current = false
    const next = Number(input.value)
    if (next === (sent.current?.value ?? value)) {
      // Back where it was: nothing to keep apart from the stored value.
      if (sent.current === null) setDraft(null)
      return
    }
    const request = { value: next }
    sent.current = request
    const settled = () => {
      if (sent.current !== request) return
      sent.current = null
      // A slider that is being moved again keeps its position.
      if (!moved.current) setDraft(null)
    }
    onCommit(next).then(settled, settled)
  }

  const commitOn = (event: SyntheticEvent<HTMLInputElement>) => commit(event.currentTarget)

  // Screen readers on phones move a slider without a key or a pointer. Only the
  // `change` event of the browser ends that, and React does not pass it on.
  function listenForChange(input: HTMLInputElement) {
    const changed = () => {
      if (!keyHeld.current) commit(input)
    }
    input.addEventListener('change', changed)
    return () => input.removeEventListener('change', changed)
  }

  const shown = draft ?? value
  const input = (
    <input
      {...inputProps}
      ref={listenForChange}
      type="range"
      value={shown}
      aria-valuetext={valueText?.(shown)}
      onChange={e => {
        moved.current = true
        setDraft(Number(e.target.value))
      }}
      onPointerUp={commitOn}
      // A touch that the browser takes over for scrolling ends without a pointer-up.
      onTouchEnd={commitOn}
      onKeyDown={() => {
        keyHeld.current = true
      }}
      onKeyUp={event => {
        keyHeld.current = false
        commitOn(event)
      }}
      onBlur={event => {
        keyHeld.current = false
        commitOn(event)
      }}
    />
  )
  return <>{children(input, shown)}</>
}
