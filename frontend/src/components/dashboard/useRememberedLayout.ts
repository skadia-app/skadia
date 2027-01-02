import { useEffect, useState } from 'react'
import { useUser } from '@/providers/UserProvider'

/** What the arrangement depends on. Undefined if it is not known. */
export interface Present {
  /** A picture or a curve of the latest activity. */
  picture?: boolean
  readiness?: boolean
  hrv?: boolean
  weight?: boolean
  /** How many open tasks are shown. */
  tasks?: number
  /** In the last seven days. */
  training?: boolean
  /** The latest activity is a flat tour. */
  flat?: boolean
}

function stored(key: string): Present {
  try {
    const value = JSON.parse(localStorage.getItem(key) ?? '{}') as Present | null
    const known = (part: unknown) => (typeof part === 'boolean' ? part : undefined)
    return {
      picture: known(value?.picture),
      readiness: known(value?.readiness),
      hrv: known(value?.hrv),
      weight: known(value?.weight),
      tasks: typeof value?.tasks === 'number' ? value.tasks : undefined,
      training: known(value?.training),
      flat: known(value?.flat),
    }
  } catch {
    return {}
  }
}

/**
 * What this browser last saw on the dashboard of the account, so that the
 * placeholders stand where the content will be.
 */
export function useRememberedLayout() {
  const { user } = useUser()
  const key = `skadia-dashboard-layout:${user?.user_id ?? ''}`
  return { key, remembered: useState(() => stored(key))[0] }
}

/** Keeps what is known now for the next visit, and the rest as it was. */
export function useRemember(key: string, { picture, readiness, hrv, weight, tasks, training, flat }: Present) {
  useEffect(() => {
    const before = stored(key)
    try {
      localStorage.setItem(
        key,
        JSON.stringify({
          picture: picture ?? before.picture,
          readiness: readiness ?? before.readiness,
          hrv: hrv ?? before.hrv,
          weight: weight ?? before.weight,
          tasks: tasks ?? before.tasks,
          training: training ?? before.training,
          flat: flat ?? before.flat,
        }),
      )
    } catch {
      // Without storage the placeholders start the same each time.
    }
  }, [key, picture, readiness, hrv, weight, tasks, training, flat])
}
