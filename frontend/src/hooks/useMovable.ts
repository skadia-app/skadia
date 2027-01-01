import { useCallback, useState } from 'react'

/**
 * A place in the page that can change without starting its content anew.
 * Render the content once with `createPortal(content, host)` and give `place`
 * as `ref` to the element that shall hold it.
 */
export function useMovable() {
  const [host] = useState(() => {
    const element = document.createElement('div')
    element.className = 'h-full'
    return element
  })
  const place = useCallback((slot: HTMLElement | null) => void slot?.appendChild(host), [host])
  return { host, place }
}
