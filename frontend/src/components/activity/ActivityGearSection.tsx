import { useState, type ReactNode } from 'react'
import { Link } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { setActivityDetail } from '@/lib/activityDetailCache'
import { useTranslation } from 'react-i18next'
import { ApiError } from '@/api/client'
import type { ActivityGearAssignment, Gear } from '@/api/types'
import { addActivityGearAssignment, fetchActivity, removeActivityGearAssignment } from '@/api/activities'
import { fetchGear } from '@/api/gear'
import { gearAssignmentBlock } from '@/api/workshopGuard'
import GearAssignmentBlocked from '@/components/activity/GearAssignmentBlocked'
import { getActiveSchema } from '@/lib/gearSchema'
import { partitionGearBySport, sportGroupsGear } from '@/lib/gearSportFit'
import { normalizeSportTuple, PROMOTE_SUB_TYPE, sportLabel } from '@/lib/sportTaxonomy'
import {
  assignmentRoleLabel,
  gearTypeDefaultsToPrimary,
  gearTypeLabel as schemaGearTypeLabel,
} from '@/lib/gearSchemaHelpers'
import { isSupportedLanguage, localeForLanguage, type SupportedLanguage, FALLBACK_LANGUAGE } from '@/i18n/languages'
import { useDuplicateNameDetails } from '@/components/gear/workshop/equipmentNames'
import { invalidateAfterGearChange } from '@/lib/gearInvalidation'

interface ActivityGearSectionProps {
  activityId: string
  assignments?: ActivityGearAssignment[]
  /** Activity sport; the picker lists gear meant for it first, then all other gear. */
  sportType?: string | null
  subType?: string | null
}

function currentLanguage(language: string): SupportedLanguage {
  const normalized = language.split('-')[0]
  return isSupportedLanguage(normalized) ? normalized : FALLBACK_LANGUAGE
}

function gearTypeLabel(type: string, language: SupportedLanguage): string {
  return schemaGearTypeLabel(getActiveSchema(), type, language)
}

export default function ActivityGearSection(props: ActivityGearSectionProps) {
  const { data: gearList } = useQuery({
    queryKey: ['gear-list'],
    queryFn: () => fetchGear(false),
    staleTime: 60_000,
  })
  return <RecordingGear key={props.activityId} {...props} gearList={gearList} />
}

function RecordingGear({
  gearList,
  activityId,
  assignments = [],
  sportType,
  subType,
}: ActivityGearSectionProps & { gearList?: Gear[] }) {
  const queryClient = useQueryClient()
  const { t, i18n } = useTranslation()
  const language = currentLanguage(i18n.language)
  const locale = localeForLanguage(language)
  const [adding, setAdding] = useState(false)
  const [errorMessage, setErrorMessage] = useState<ReactNode>(null)

  function activitySportLabel(): string {
    const tuple = normalizeSportTuple(sportType ?? '', subType ?? null)
    return sportLabel(tuple.sportType, PROMOTE_SUB_TYPE.has(tuple.sportType) ? tuple.subType : null, { language })
  }

  const assignedGearIds = new Set(assignments.map(a => a.gear_id))
  const primaryGearId = assignments.find(a => a.role_key === 'primary')?.gear_id
  const availableGear = (gearList ?? [])
    .filter(g => !g.is_retired)
    .filter(g => !assignedGearIds.has(g.id))
    .sort((a, b) => a.name.localeCompare(b.name, locale))
  const groupedGear = partitionGearBySport(availableGear, sportType, subType)
  const gearGroups = sportGroupsGear(sportType, subType)
    ? [
        {
          key: 'matching',
          label: t('activityGear.matchingSport', { sport: activitySportLabel() }),
          gear: groupedGear.matching,
        },
        { key: 'unrestricted', label: t('activityGear.unrestrictedGear'), gear: groupedGear.unrestricted },
        { key: 'other', label: t('activityGear.otherGear'), gear: groupedGear.other },
      ].filter(group => group.gear.length > 0)
    : []

  // Two pieces of equipment with one name stay apart by model, date or order.
  const nameDetails = useDuplicateNameDetails(gearList ?? [], gearList ?? [])
  const fullName = (id: string, name: string) => [name, nameDetails.get(id)].filter(Boolean).join(' · ')

  const refreshActivity = async () => {
    const updated = await fetchActivity(activityId)
    setActivityDetail(queryClient, activityId, updated)
    // The equipment linked above counts this activity now, including its view at the activity start.
    void invalidateAfterGearChange(queryClient, { writtenActivityId: activityId })
  }

  function gearName(id?: string) {
    return assignments.find(a => a.gear_id === id)?.gear_name ?? gearList?.find(g => g.id === id)?.name
  }

  function assignmentError(error: unknown, gearId?: string) {
    const block = gearAssignmentBlock(error)
    if (block && gearId) {
      setErrorMessage(<GearAssignmentBlocked block={block} gearId={gearId} name={gearName(gearId) ?? ''} />)
      return
    }
    if (error instanceof ApiError && error.status === 404) {
      setErrorMessage(t('activityGear.errors.notFound'))
      return
    }
    if (!(error instanceof ApiError) || error.status !== 409 || error.json?.error !== 'gear_assignment_conflict') {
      setErrorMessage(t('activityGear.errors.retry'))
      return
    }
    const details = error.json.details as { gear_id?: string; field?: string; values?: unknown } | undefined
    const name = gearName(details?.gear_id)
    if (name && details?.field) {
      const field = t(`activityGear.conflicts.${details.field}`)
      const values = Array.isArray(details.values) ? details.values.join(' / ') : ''
      setErrorMessage(t('activityGear.errors.conflict', { name, field, values: values ? ` (${values})` : '' }))
      return
    }
    setErrorMessage(t('activityGear.errors.retry'))
  }

  const addMut = useMutation({
    mutationFn: (gearId: string) => addActivityGearAssignment(activityId, gearId),
    onMutate: () => {
      setErrorMessage(null)
    },
    onSuccess: async () => {
      setAdding(false)
      await refreshActivity()
    },
    onError: assignmentError,
  })

  const removeMut = useMutation({
    mutationFn: (assignmentId: string) => removeActivityGearAssignment(activityId, assignmentId),
    onMutate: () => {
      setErrorMessage(null)
    },
    onSuccess: refreshActivity,
    onError: error => assignmentError(error),
  })

  // Makes an assigned item the primary gear, whatever role it holds. The
  // previous primary gear stays on the activity (as additional gear, or in its
  // type's usual role such as worn), so nothing is lost and no dialog is needed.
  const primaryMut = useMutation({
    mutationFn: (gearId: string) => addActivityGearAssignment(activityId, gearId, 'primary'),
    onMutate: () => {
      setErrorMessage(null)
    },
    onSuccess: refreshActivity,
    onError: assignmentError,
  })

  const busy = addMut.isPending || removeMut.isPending || primaryMut.isPending

  const gearOption = (gear: (typeof availableGear)[number]) => (
    <option key={gear.id} value={gear.id}>
      {fullName(gear.id, gear.name)} ({gearTypeLabel(gear.type, language)})
    </option>
  )

  return (
    <div className="space-y-2">
      <div className="flex items-start gap-2">
        <button
          type="button"
          onClick={() => {
            setErrorMessage(null)
            setAdding(open => !open)
          }}
          disabled={busy}
          className="inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-full bg-neutral-100 text-xs font-medium text-neutral-500 transition-colors hover:bg-neutral-200 disabled:opacity-50 dark:bg-neutral-800 dark:text-neutral-400 dark:hover:bg-neutral-700"
          title={t('activityGear.add')}
          aria-label={t('activityGear.add')}
        >
          +
        </button>
        <div className="min-w-0 flex-1 space-y-1">
          {assignments.length === 0 && !adding && (
            <div className="py-1 text-sm text-neutral-500 dark:text-neutral-400">{t('activityGear.none')}</div>
          )}

          {assignments.map(assignment => {
            const name = fullName(assignment.gear_id, assignment.gear_name)
            return (
              <div
                key={assignment.id}
                className="min-w-0 rounded-md px-0.5 py-1 text-sm hover:bg-neutral-50 dark:hover:bg-neutral-800"
              >
                <Link
                  to={`/gear/${assignment.gear_id}?${new URLSearchParams({ activity: activityId })}`}
                  title={name}
                  className="block wrap-anywhere font-medium text-neutral-800 hover:text-accent-DEFAULT dark:text-neutral-100 dark:hover:text-accent-DEFAULT"
                >
                  {name}
                </Link>
                <div className="flex items-center justify-between gap-1">
                  <span className="wrap-anywhere text-xs text-neutral-500 dark:text-neutral-400">
                    {assignmentRoleLabel(getActiveSchema(), assignment.role_key, language) ||
                      assignment.role_label ||
                      gearTypeLabel(assignment.gear_type, language)}
                  </span>
                  {assignment.gear_id !== primaryGearId &&
                    gearTypeDefaultsToPrimary(getActiveSchema(), assignment.gear_type) && (
                      <button
                        type="button"
                        onClick={() => primaryMut.mutate(assignment.gear_id)}
                        disabled={busy}
                        className="ml-auto shrink-0 cursor-pointer text-xs text-accent-DEFAULT hover:underline disabled:opacity-50"
                        aria-label={t('activityGear.makePrimaryFor', { name })}
                      >
                        {t('activityGear.makePrimary')}
                      </button>
                    )}
                  <button
                    type="button"
                    onClick={() => removeMut.mutate(assignment.id)}
                    disabled={busy}
                    className="size-6 shrink-0 cursor-pointer rounded text-neutral-500 hover:text-red-600 disabled:opacity-40 dark:text-neutral-400 dark:hover:text-red-400"
                    title={t('activityGear.remove', { name })}
                    aria-label={t('activityGear.remove', { name })}
                  >
                    &times;
                  </button>
                </div>
              </div>
            )
          })}

          {adding && (
            <select
              autoFocus
              aria-label={t('activityGear.choose')}
              value=""
              disabled={busy}
              onChange={event => {
                if (event.target.value) addMut.mutate(event.target.value)
              }}
              className="w-full rounded-md border border-neutral-200 bg-white px-2 py-1.5 text-sm text-neutral-900 outline-none focus:border-orange-400 dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-100"
            >
              <option value="">
                {availableGear.length ? t('activityGear.choose') : t('activityGear.noActiveGear')}
              </option>
              {gearGroups.length > 1
                ? gearGroups.map(group => (
                    <optgroup key={group.key} label={group.label}>
                      {group.gear.map(gearOption)}
                    </optgroup>
                  ))
                : availableGear.map(gearOption)}
            </select>
          )}

          {busy && (
            <div className="text-xs text-neutral-500 dark:text-neutral-400" aria-live="polite">
              {t('activityGear.updating')}
            </div>
          )}

          {errorMessage && (
            <div
              className="rounded-md bg-red-50 px-2 py-1.5 text-xs text-red-700 dark:bg-red-950/30 dark:text-red-300"
              role="alert"
            >
              <div className="font-semibold">{t('activityGear.errors.updateFailed')}</div>
              <div>{errorMessage}</div>
            </div>
          )}
        </div>
      </div>
    </div>
  )
}
