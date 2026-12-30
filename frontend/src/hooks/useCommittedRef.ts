import { useEffect, useRef } from 'react'

/** Sync the ref after each value change, while imperative callbacks may update it immediately. */
export function useCommittedRef<T>(value: T, initial: T = value) {
  const ref = useRef(initial)
  useEffect(() => {
    ref.current = value
  }, [value])
  return ref
}
