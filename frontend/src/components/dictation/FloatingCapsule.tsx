import { useLayoutEffect, useRef } from 'react'
import { createPortal } from 'react-dom'
import type { Dictation } from '@/lib/dictation/controller'
import { DictationCapsule } from './DictationCapsule'

const GAP = 6
const MARGIN = 8

/** The capsule next to a field that has no microphone of its own. */
export function FloatingCapsule({ dictation, onStop }: { dictation: Dictation; onStop: () => void }) {
  const ref = useRef<HTMLDivElement>(null)
  const { field } = dictation

  // Follows the field through scrolling, growing and moving dialogs.
  useLayoutEffect(() => {
    let frame = 0
    const place = () => {
      frame = requestAnimationFrame(place)
      const capsule = ref.current
      if (!capsule || !field.isConnected) return
      const near = field.getBoundingClientRect()
      const { width, height } = capsule.getBoundingClientRect()
      const below = near.bottom + GAP
      const top = below + height + MARGIN <= window.innerHeight ? below : near.top - GAP - height
      capsule.style.top = `${Math.max(MARGIN, Math.min(top, window.innerHeight - height - MARGIN))}px`
      capsule.style.left = `${Math.max(MARGIN, Math.min(near.right - width, window.innerWidth - width - MARGIN))}px`
    }
    place()
    return () => cancelAnimationFrame(frame)
  }, [field])

  // A press here is not one outside of the dialog or menu that holds the field.
  useLayoutEffect(() => {
    const capsule = ref.current
    const keep = (e: Event) => {
      e.preventDefault()
      e.stopPropagation()
    }
    capsule?.addEventListener('pointerdown', keep)
    capsule?.addEventListener('mousedown', keep)
    return () => {
      capsule?.removeEventListener('pointerdown', keep)
      capsule?.removeEventListener('mousedown', keep)
    }
  }, [])

  return createPortal(
    <div ref={ref} className="fixed z-[390]">
      <DictationCapsule dictation={dictation} onStop={onStop} className="shadow-lg" />
    </div>,
    document.body,
  )
}
