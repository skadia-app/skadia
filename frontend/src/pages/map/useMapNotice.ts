import { useCallback, useEffect, useState } from 'react'

/** How long a notice about the view stays. */
export const NOTICE_MS = 4000

/** A short text above the view modes that goes away by itself. */
export function useMapNotice() {
  const [notice, setNotice] = useState<{ text: string } | null>(null)
  useEffect(() => {
    if (!notice) return
    const timer = setTimeout(() => setNotice(null), NOTICE_MS)
    return () => clearTimeout(timer)
  }, [notice])
  const show = useCallback((text: string | null) => setNotice(text === null ? null : { text }), [])
  return [notice?.text ?? null, show] as const
}
