import { skipToken, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query'
import { useEffect } from 'react'
import { fetchTags, type Tag } from '@/api/tags'

const list = { queryKey: ['tags'], exact: true }
const confirmedKey = ['confirmed-tags-without-list']
const empty: Tag[] = []

function visibleKey(client: QueryClient) {
  return client.getQueryData(list.queryKey) === undefined ? confirmedKey : list.queryKey
}

// Mutation responses omit list-only fields such as the zone. Apply only the fields owned by each action.
export function updateListedTag(
  client: QueryClient,
  id: string,
  changes: Pick<Tag, 'cover_file_id'> | Pick<Tag, 'lat' | 'lng'>,
) {
  client.setQueryData<Tag[]>(visibleKey(client), tags =>
    tags?.map(tag => (tag.id === id ? { ...tag, ...changes } : tag)),
  )
}

/** A read predating the POST cannot tell us whether the tag exists, even after a lost response. */
export function refreshTagList(client: QueryClient, created?: Tag) {
  void client.cancelQueries(list)
  if (created) {
    client.setQueryData<Tag[]>(visibleKey(client), (tags = []) => [
      ...tags.filter(tag => tag.id !== created.id),
      created,
    ])
  }
  void client.invalidateQueries(list)
}

export function useTagList() {
  const client = useQueryClient()
  const query = useQuery({ queryKey: list.queryKey, queryFn: fetchTags, enabled: true })
  // Keep confirmed rows across navigation without seeding an incomplete ['tags'] cache.
  const { data: confirmed } = useQuery<Tag[]>({ queryKey: confirmedKey, queryFn: skipToken })
  useEffect(() => {
    if (query.data && confirmed?.length) client.setQueryData(confirmedKey, empty)
  }, [client, query.data, confirmed])

  return {
    tags: query.data ?? confirmed ?? empty,
    completeList: query.data,
    partial: !query.data && Boolean(confirmed?.length),
    isFetching: query.isFetching,
    status: {
      loading: query.isPending || (query.isError && query.isFetching),
      failed: query.isError && !query.isFetching,
      retry: () => void query.refetch(),
    },
  }
}
