import { useEffect, useRef } from 'react'

/** Tells callbacks that run later whether the component is still on the page. */
export function useIsMounted() {
  const mounted = useRef(true)
  useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
    }
  }, [])
  return mounted
}
