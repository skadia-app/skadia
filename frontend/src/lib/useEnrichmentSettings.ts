import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { fetchEnrichmentSettings, updateEnrichmentSettings } from '@/api/enrichment'
import type { EnrichmentSettings } from '@/api/types'
import { useToast } from '@/lib/toast'
import { useTranslation } from 'react-i18next'

const QUERY_KEY = ['enrichment-settings'] as const

export function useEnrichmentSettings() {
  const queryClient = useQueryClient()
  const { addToast } = useToast()
  const { t } = useTranslation()

  const query = useQuery({
    queryKey: QUERY_KEY,
    queryFn: fetchEnrichmentSettings,
  })

  // A read that is still on its way holds the state before the change.
  const dropReads = () => queryClient.cancelQueries({ queryKey: QUERY_KEY })

  const mutation = useMutation({
    // One after another: a slider sends every step, and the last one must win.
    scope: { id: 'enrichment-settings' },
    mutationFn: async (patch: Partial<EnrichmentSettings>) => {
      await dropReads()
      return updateEnrichmentSettings(patch)
    },
    onSuccess: async updated => {
      await dropReads()
      queryClient.setQueryData(QUERY_KEY, updated)
    },
    onError: () => {
      queryClient.invalidateQueries({ queryKey: QUERY_KEY })
      addToast({ type: 'error', title: t('settingsPage.analysis.saveFailed'), duration: 0 })
    },
  })

  return {
    settings: query.data,
    isLoading: query.isLoading,
    isError: query.isError,
    refetch: query.refetch,
    mutation,
  }
}
