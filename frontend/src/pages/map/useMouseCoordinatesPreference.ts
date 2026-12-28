import { useState } from 'react'
import { ANONYMOUS_USER_ID, useCurrentUserId } from '@/providers/UserProvider'

function readPreference(key: string | null): boolean {
  if (!key) return false
  try {
    return localStorage.getItem(key) === '1'
  } catch {
    return false
  }
}

export function useMouseCoordinatesPreference() {
  const accountId = useCurrentUserId()
  const key = accountId && accountId !== ANONYMOUS_USER_ID ? `skadia:map:mouse-coordinates:${accountId}` : null
  const [preference, setPreference] = useState(() => ({ key, enabled: readPreference(key) }))
  if (preference.key !== key) {
    setPreference({ key, enabled: readPreference(key) })
  }

  return {
    enabled: preference.key === key && preference.enabled,
    setEnabled(enabled: boolean) {
      setPreference({ key, enabled })
      if (!key) return
      try {
        localStorage.setItem(key, enabled ? '1' : '0')
      } catch {
        // Keep the choice in this view when storage is unavailable.
      }
    },
  }
}
