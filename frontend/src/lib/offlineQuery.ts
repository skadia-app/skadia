import type { Query } from '@tanstack/react-query'

/**
 * Query options for lists that say when there is no connection. By default a
 * query waits silently for the network and looks as if it were still loading.
 * With these it reports the error once the usual retry has failed too, and runs
 * again when the network is back.
 */
export const REPORT_OFFLINE = {
  networkMode: 'always',
  refetchOnReconnect: (query: Pick<Query, 'state'>) => (query.state.status === 'error' ? 'always' : true),
} as const
