import { act } from '@testing-library/react'
import { vi } from 'vitest'

/** As in a browser, a new observer reports right away that the end of the list is in view. */
export function stubVisibleListEnd() {
  vi.stubGlobal(
    'IntersectionObserver',
    class {
      private connected = true
      constructor(private callback: (entries: { isIntersecting: boolean }[]) => void) {}
      observe(element: Element) {
        setTimeout(() => this.connected && element.isConnected && this.callback([{ isIntersecting: true }]))
      }
      disconnect() {
        this.connected = false
      }
    },
  )
}

/** Fails after a moment, so that a list is seen as loading before it fails. */
export const failLater = () =>
  new Promise<never>((_, reject) => {
    setTimeout(() => reject(new Error('boom')), 5)
  })

/** Answers after a moment, as a server does, so that a list is seen as loading in between. */
export const answerLater = <T>(answer: T) => new Promise<T>(resolve => setTimeout(() => resolve(answer), 5))

/** Effects run when act ends, so a single long wait would allow only one more round of a loop. */
export async function settle() {
  for (let round = 0; round < 8; round++) {
    await act(() => new Promise<void>(resolve => setTimeout(resolve, 20)))
  }
}
