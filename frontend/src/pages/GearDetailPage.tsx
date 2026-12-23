import { useState } from 'react'
import { useParams, Link } from 'react-router-dom'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'
import { getActiveSchema } from '@/lib/gearSchema'
import { gearTypeScope } from '@/lib/gearSchemaHelpers'
import { fetchGearDetail, updateGear, updateGearStatus, getGearCosts } from '@/api/gear'
import type { Gear, GearStatus } from '@/api/types'
import GearForm from '@/components/GearForm'
import GearDetailHeader from '@/components/gear/detail/GearDetailHeader'
import GearDetailTabs from '@/components/gear/detail/GearDetailTabs'

export default function GearDetailPage() {
  const { id } = useParams<{ id: string }>()
  const queryClient = useQueryClient()
  const { t } = useTranslation()
  const [editing, setEditing] = useState(false)

  const { data: gear, isLoading } = useQuery({
    queryKey: ['gear-detail', id],
    queryFn: () => fetchGearDetail(id!),
    enabled: !!id,
  })

  const costs = useQuery({
    queryKey: ['gear-costs', id],
    queryFn: () => getGearCosts(id!),
    enabled: !!id,
  })

  // A total that could not be refreshed may be wrong by now.
  const costSummary = costs.isError ? undefined : costs.data

  function cacheGear(updated: Gear) {
    queryClient.setQueryData(['gear-detail', id], updated)
    queryClient.invalidateQueries({ queryKey: ['gear'] })
  }

  const updateMutation = useMutation({
    mutationFn: (data: Partial<Gear>) => updateGear(id!, data),
    onSuccess: updated => {
      cacheGear(updated)
      setEditing(false)
    },
  })

  const statusMutation = useMutation({
    mutationFn: (status: GearStatus) => updateGearStatus(id!, status),
    onSuccess: cacheGear,
  })

  if (isLoading) {
    return (
      <div className="flex items-center justify-center h-64 text-neutral-400">{t('gearPages.common.loadingGear')}</div>
    )
  }

  if (!gear) {
    return (
      <div className="flex flex-col items-center justify-center h-64 gap-4">
        <span className="text-neutral-400">{t('gearPages.detail.notFound')}</span>
        <Link to="/gear" className="text-sm text-accent-DEFAULT hover:text-accent-600">
          {t('gearPages.common.backToOverview')}
        </Link>
      </div>
    )
  }

  return (
    <div className="space-y-6">
      <Link
        to="/gear"
        className="inline-flex items-center gap-1 text-sm text-neutral-500 dark:text-neutral-400 hover:text-neutral-900 dark:hover:text-neutral-200 transition-colors"
      >
        <span>&#8592;</span> {t('gearPages.detail.allGear')}
      </Link>

      {editing ? (
        <div className="border border-neutral-200 dark:border-neutral-800 rounded-xl p-6">
          <h2 className="text-lg font-medium text-neutral-900 dark:text-neutral-100 mb-4">
            {t('gearPages.actions.edit')}
          </h2>
          <GearForm
            gear={gear}
            categoryScope={gearTypeScope(getActiveSchema(), gear.type, gear.scope)}
            onSave={data => updateMutation.mutate(data)}
            onCancel={() => setEditing(false)}
            isSaving={updateMutation.isPending}
          />
        </div>
      ) : (
        <>
          <GearDetailHeader
            gear={gear}
            onEdit={() => setEditing(true)}
            onStatusChange={statusMutation.mutate}
            statusPending={statusMutation.isPending}
          />
          <GearDetailTabs
            gear={gear}
            costSummary={costSummary ?? null}
            onSportsSave={predicates => updateMutation.mutate({ applicable_sport_predicates: predicates })}
          />
        </>
      )}
    </div>
  )
}
