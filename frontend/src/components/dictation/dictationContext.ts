import { createContext, useContext } from 'react'
import type { Dictation } from '@/lib/dictation/controller'

/** `hidden`: nothing to see, and the keys belong to the browser. */
export type DictationAvailability = 'hidden' | 'insecure' | 'loading' | 'failed' | 'ready'

export interface DictationContextValue {
  availability: DictationAvailability
  /** All that still record or wait for their last words, the newest last. */
  dictations: readonly Dictation[]
  /** Starts in the field, or says why it cannot. */
  start: (field: HTMLElement) => void
  stop: (dictation: Dictation) => void
  /** Ends what runs in the field and waits for its last words. True if all text is in the field. */
  complete: (field: HTMLElement) => Promise<boolean>
  /** A field with a microphone of its own shows the recording itself. Returns how to take that back. */
  claim: (field: HTMLElement) => () => void
}

export const DictationContext = createContext<DictationContextValue | null>(null)

/** Null on pages without dictation, e.g. before the login. */
export function useDictation(): DictationContextValue | null {
  return useContext(DictationContext)
}
