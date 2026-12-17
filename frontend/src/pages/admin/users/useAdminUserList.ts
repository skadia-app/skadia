import { useState, useCallback } from 'react'
import { useQuery } from '@tanstack/react-query'
import { getAdminSettings } from '@/api/adminSettings'
import { getAdminUsers, getMe, type AdminUser } from '@/api/auth'
import { ADMIN_SETTINGS_KEY } from '@/lib/queryKeys'
import { useDebounce } from '@/lib/useDebounce'

const PAGE_SIZE = 50

export function useAdminUserList() {
  const [searchInput, setSearchInput] = useState('')
  const debouncedSearch = useDebounce(searchInput, 300)
  const [statusFilter, setStatusFilter] = useState('active')
  const [offset, setOffset] = useState(0)

  const { data, isLoading, isError } = useQuery({
    queryKey: ['admin-users', debouncedSearch, statusFilter, offset],
    queryFn: () =>
      getAdminUsers({
        search: debouncedSearch || undefined,
        status: statusFilter,
        limit: PAGE_SIZE,
        offset,
      }),
  })

  // Current user (to detect self)
  const { data: me } = useQuery({
    queryKey: ['me'],
    queryFn: getMe,
    staleTime: 60_000,
  })
  const currentUserId = me?.user_id ?? ''

  // Global hotfolder mode (to conditionally show hotfolder toggle)
  const { data: adminSettings } = useQuery({
    queryKey: ADMIN_SETTINGS_KEY,
    queryFn: getAdminSettings,
    staleTime: 60_000,
  })
  const hotfolderGlobalMode =
    (adminSettings?.hotfolder as Record<string, { value: string }> | undefined)?.mode?.value ?? 'disabled'

  const users: AdminUser[] = data?.users ?? []
  const total: number = data?.total ?? 0
  const currentPage = Math.floor(offset / PAGE_SIZE) + 1
  const totalPages = Math.max(1, Math.ceil(total / PAGE_SIZE))

  // Reset offset when filters change
  const handleSearchChange = useCallback((value: string) => {
    setSearchInput(value)
    setOffset(0)
  }, [])

  const handleStatusChange = useCallback((value: string) => {
    setStatusFilter(value)
    setOffset(0)
  }, [])

  return {
    users,
    isLoading,
    isError,
    currentUserId,
    hotfolderGlobalMode,
    filters: {
      searchInput,
      statusFilter,
      handleSearchChange,
      handleStatusChange,
    },
    pagination: {
      total,
      currentPage,
      totalPages,
      rangeStart: offset + 1,
      rangeEnd: Math.min(offset + PAGE_SIZE, total),
      hasPrevious: offset !== 0,
      hasNext: offset + PAGE_SIZE < total,
      previousPage: () => setOffset(Math.max(0, offset - PAGE_SIZE)),
      nextPage: () => setOffset(offset + PAGE_SIZE),
    },
  }
}
