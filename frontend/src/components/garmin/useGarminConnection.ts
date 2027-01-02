import { useMutation, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query'
import { fetchGarminState, type GarminConnection, type GarminState } from '@/api/garminConnection'
import { useActiveJobs } from '@/lib/useActiveJobs'
import { GARMIN_CONNECTION_KEY } from '@/lib/queryKeys'

/** Whether there is anything to fetch. Health values do not wait for the selection of activities. */
export function garminHasWork(c: GarminConnection): boolean {
  return c.selection_confirmed || c.health.some(health => health.enabled)
}

/** Whether the server fetches by itself or on request. */
export function garminIsActive(c: GarminConnection): boolean {
  return garminHasWork(c) && !c.paused && !c.key_needed
}

/** Whether Garmin asked for a break that is not over yet. */
export function garminIsThrottled(c: GarminConnection, now = Date.now()): boolean {
  return c.throttled_until !== null && Date.parse(c.throttled_until) > now
}

/** Whether the server is about to fetch: due, and nothing in the way. */
export function garminFetchDue(c: GarminConnection, now = Date.now()): boolean {
  return !garminIsThrottled(c, now) && c.next_fetch_at !== null && Date.parse(c.next_fetch_at) <= now
}

/** How long to wait before asking for news, in milliseconds. */
export function garminNewsAfter(c: GarminConnection | null | undefined, running: boolean): number | false {
  if (!c || !garminIsActive(c)) return false
  // A fetch without anything new leaves no job that would tell of its end.
  return running || garminFetchDue(c) ? 5_000 : 60_000
}

/** The connection of the account to Garmin, and whether a fetch runs now. */
export function useGarminConnection() {
  const { jobs } = useActiveJobs()
  const running = jobs.some(job => job.job_type === 'garmin.fetch' && job.status === 'running')
  const query = useQuery({
    queryKey: GARMIN_CONNECTION_KEY,
    queryFn: fetchGarminState,
    refetchInterval: ({ state: { data } }) => garminNewsAfter(data?.connection, running),
  })
  return { ...query, connection: query.data?.connection, failures: query.data?.failures ?? [], running }
}

export function storeGarminConnection(client: QueryClient, connection: GarminConnection | null) {
  client.setQueryData<GarminState>(GARMIN_CONNECTION_KEY, state => ({
    connection,
    failures: connection ? (state?.failures ?? []) : [],
  }))
}

/** An action that answers with the connection it leaves behind. */
export function useGarminAction<T = void>(action: (input: T) => Promise<GarminConnection | void>) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: async (input: T) => {
      // An answer that is on its way still shows the state before.
      await client.cancelQueries({ queryKey: GARMIN_CONNECTION_KEY })
      return action(input)
    },
    onSuccess: connection => storeGarminConnection(client, connection ?? null),
    // The failures, and after a refusal the connection, can have changed too.
    onSettled: () => void client.invalidateQueries({ queryKey: GARMIN_CONNECTION_KEY }),
  })
}
