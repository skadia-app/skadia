import { useCallback, useSyncExternalStore } from 'react'

const media = (query: string) => (typeof window.matchMedia === 'function' ? window.matchMedia(query) : undefined)

/** Whether the screen matches a media query now, following every change; `fallback` where a browser cannot tell. */
export function useMediaQuery(query: string, fallback = false): boolean {
  const subscribe = useCallback(
    (listener: () => void) => {
      const list = media(query)
      list?.addEventListener('change', listener)
      return () => list?.removeEventListener('change', listener)
    },
    [query],
  )
  return useSyncExternalStore(
    subscribe,
    () => media(query)?.matches ?? fallback,
    () => fallback,
  )
}
