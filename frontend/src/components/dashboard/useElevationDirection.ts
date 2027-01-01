import { useState } from 'react'

export type ElevationDirection = 'ascent' | 'descent'

const STORAGE_KEY = 'skadia-dashboard-elevation'

function stored(): ElevationDirection {
  try {
    return localStorage.getItem(STORAGE_KEY) === 'descent' ? 'descent' : 'ascent'
  } catch {
    return 'ascent'
  }
}

/** Whether totals show the ascent or the descent, remembered in this browser. */
export function useElevationDirection() {
  const [direction, setDirection] = useState(stored)
  return {
    direction,
    setDirection: (next: ElevationDirection) => {
      setDirection(next)
      try {
        localStorage.setItem(STORAGE_KEY, next)
      } catch {
        // Without storage the choice holds until the page is left.
      }
    },
  }
}
