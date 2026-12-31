import { useState, useMemo, useEffect, useEffectEvent, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import type { ActivityPreview } from '@/api/activitySummary'
import { apiFetch } from '@/lib/auth'
import { throwOnApiResponse } from '@/api/client'
import { isInvalidSportTupleError, resolveSportConflict } from '@/api/sportConflict'
import { useToast } from '@/lib/toast'
import { CATEGORIES, SPORT_DEFS, getSportDef, normalizeSportTuple } from '@/lib/sportTaxonomy'
import {
  activitySportTuple,
  completeSportTuple,
  isSelectableSportConflictSource,
  sportConflictModifiers,
  sportConflictSourcePayload,
  sportConflictSources,
  sportConflictTupleLabel,
  type SportConflictMetaFields,
  type SportConflictSide,
  type SportConflictSourceTuple,
} from '@/lib/sportConflict'
import { importSourceLabel } from '@/lib/importSource'
import { ActivityPreviewSummary } from '@/components/ActivityPreviewSummary'
import { skippedScopesToast } from '@/components/ScopeCheckboxList'
import { SportChoiceCard } from '@/components/SportChoiceCard'
import { ModalShell } from '@/components/ui/ModalShell'
import { Pill } from '@/components/ui/Pill'
import { localizeString, supportedLanguageFrom } from '@/i18n/localizedString'

/** Fields the dialog reads; a bare id with `sport_conflict_pending` makes it load the rest. */
export type SportConflictModalActivity = Pick<ActivityPreview, 'id'> &
  Partial<ActivityPreview> & {
    sport_conflict_pending?: boolean
    sport_conflict?: (SportConflictMetaFields & { platform_source?: string; file_source?: string }) | null
  }

function hasSummary(activity: SportConflictModalActivity): activity is SportConflictModalActivity & ActivityPreview {
  return Boolean(activity.started_at && activity.sport_type)
}

interface SportConflictModalProps {
  activity: SportConflictModalActivity
  open: boolean
  onClose: () => void
  onResolved: () => void
  /**
   * Source whose sport family the picker starts on, used when a caller routes
   * a non-selectable source tuple here.
   */
  initialFocusSide?: SportConflictSide
}

type Selection = {
  key: string
  /** The sport to apply; null keeps the current one. */
  tuple: SportConflictSourceTuple | null
}

type SportPickerEntry = {
  sportType: string
  subType: string
  label: string
  displayLabel: string
  category: string
  categoryKey: string
}

export default function SportConflictModal({
  activity,
  open,
  onClose,
  onResolved,
  initialFocusSide,
}: SportConflictModalProps) {
  const { t, i18n } = useTranslation()
  const language = supportedLanguageFrom(i18n.language)
  const [search, setSearch] = useState('')
  const [loading, setLoading] = useState(false)
  const [selection, setSelection] = useState<Selection | null>(null)
  // Source whose non-selectable tuple narrowed the picker to its sport family.
  const [focusSide, setFocusSide] = useState<SportConflictSide | null>(initialFocusSide ?? null)
  const searchInputRef = useRef<HTMLInputElement>(null)
  const sportListRef = useRef<HTMLDivElement>(null)
  const { addToast } = useToast()

  // If opened from ActivitiesPage (list), sport_conflict meta may be null
  // (ListActivities doesn't JOIN import_queue). Fetch full activity if needed.
  const [fullActivity, setFullActivity] = useState<SportConflictModalActivity | null>(null)
  const effectiveActivity = fullActivity ?? activity

  // Without conflict data the dialog cannot offer a valid choice, so a failed
  // load closes it; the conflict stays pending.
  const onLoadFailed = useEffectEvent(() => {
    addToast({ type: 'error', title: t('activityOperations.sportConflict.toasts.loadFailed'), duration: 0 })
    onClose()
  })

  useEffect(() => {
    const abortCtrl = new AbortController()
    if (open && !activity.sport_conflict && activity.sport_conflict_pending) {
      throwOnApiResponse<SportConflictModalActivity>(
        apiFetch(`/api/v1/activities/${activity.id}`, { signal: abortCtrl.signal }),
      )
        .then(a => {
          if (!abortCtrl.signal.aborted) setFullActivity(a)
        })
        .catch(() => {
          if (!abortCtrl.signal.aborted) onLoadFailed()
        })
    }
    if (!open) {
      setFullActivity(null)
      setSelection(null)
      setSearch('')
    }
    return () => abortCtrl.abort()
  }, [open, activity.id, activity.sport_conflict, activity.sport_conflict_pending])

  useEffect(() => {
    if (!open) setFocusSide(initialFocusSide ?? null)
  }, [open, initialFocusSide])

  const conflict = effectiveActivity.sport_conflict
  const currentTuple = effectiveActivity.sport_type
    ? activitySportTuple({ ...effectiveActivity, sport_type: effectiveActivity.sport_type })
    : null
  const sources = sportConflictSources(conflict, effectiveActivity)

  const bothGeneric = sources && sources.file.sportType === 'generic' && sources.platform.sportType === 'generic'

  const allSports = useMemo(() => {
    // Deduplicate top-level entries that share label+category (e.g. strength vs strength_training).
    // First occurrence wins; later duplicates are hidden from the picker.
    const seenTopLevel = new Set<string>()
    return SPORT_DEFS.flatMap(sd => {
      const cat = CATEGORIES.find(c => c.key === sd.categoryKey)
      const category = cat ? localizeString(cat.labels, language) : sd.categoryKey
      const entries: SportPickerEntry[] = []
      if (sd.selectable) {
        const topKey = `${sd.label}:${category}`
        if (!seenTopLevel.has(topKey)) {
          seenTopLevel.add(topKey)
          const label = localizeString(sd.labels, language)
          entries.push({
            sportType: sd.sportType,
            subType: '',
            label,
            displayLabel: label,
            category,
            categoryKey: sd.categoryKey,
          })
        }
      }
      for (const st of sd.subTypes) {
        if (st.selectable) {
          const parentLabel = localizeString(sd.labels, language)
          const subTypeLabel = localizeString(st.labels, language)
          entries.push({
            sportType: sd.sportType,
            subType: st.subType,
            label: subTypeLabel,
            displayLabel: `${parentLabel} › ${subTypeLabel}`,
            category,
            categoryKey: sd.categoryKey,
          })
        }
      }
      return entries
    })
  }, [language])

  const focusTuple = focusSide && sources ? sources[focusSide] : null

  // Selectable entries of the focused source's sport type, else of its
  // category; null when neither has a selectable entry.
  const focusEntries = useMemo(() => {
    if (!focusTuple) return null
    const normalized = normalizeSportTuple(focusTuple.sportType, focusTuple.subType)
    const sameSport = allSports.filter(s => s.sportType === normalized.sportType)
    if (sameSport.length > 0) return sameSport
    const categoryKey = getSportDef(normalized.sportType)?.categoryKey
    const sameCategory = categoryKey ? allSports.filter(s => s.categoryKey === categoryKey) : []
    return sameCategory.length > 0 ? sameCategory : null
  }, [allSports, focusTuple])

  const filtered = useMemo(() => {
    if (!search) return focusEntries ?? allSports
    const q = search.toLowerCase()
    return allSports.filter(
      s =>
        s.label.toLowerCase().includes(q) ||
        s.displayLabel.toLowerCase().includes(q) ||
        s.sportType.includes(q) ||
        s.subType.includes(q),
    )
  }, [allSports, focusEntries, search])

  const focusPicker = (side: SportConflictSide) => {
    setSelection(null)
    setSearch('')
    setFocusSide(side)
    if (sportListRef.current) sportListRef.current.scrollTop = 0
    searchInputRef.current?.focus()
  }

  const selectSource = (side: SportConflictSide) => {
    if (!sources) return
    const tuple = sources[side]
    if (!isSelectableSportConflictSource(tuple)) {
      focusPicker(side)
      return
    }
    setFocusSide(null)
    setSelection({ key: side, tuple })
  }

  const chosenTuple = selection?.tuple ?? null
  // Virtual can be switched for every choice as long as the activity has it now.
  const modifiers = chosenTuple
    ? sportConflictModifiers(
        { ...chosenTuple, isVirtual: chosenTuple.isVirtual || effectiveActivity.is_virtual === true },
        language,
      )
    : []

  const handleConfirm = async () => {
    if (!selection) return
    setLoading(true)
    try {
      const { skipped_scopes } = await resolveSportConflict(
        activity.id,
        selection.tuple ? sportConflictSourcePayload(selection.tuple) : undefined,
      )
      addToast({
        type: 'success',
        title: selection.tuple
          ? t('activityOperations.sportConflict.toasts.updated')
          : t('activityOperations.sportConflict.toasts.resolved'),
      })
      const notice = skippedScopesToast(t('activityActions.recomputeAll'), skipped_scopes)
      if (notice) addToast(notice)
      onResolved()
      onClose()
    } catch (err) {
      if (isInvalidSportTupleError(err)) {
        // The conflict stays pending; send the user back to the picker.
        addToast({
          type: 'error',
          title: t('activityOperations.sportConflict.toasts.invalidSport'),
          message: t('activityOperations.sportConflict.toasts.invalidSportHint'),
          duration: 0,
        })
        if (selection.key === 'platform' || selection.key === 'file') {
          focusPicker(selection.key)
        } else {
          setSelection(null)
        }
      } else {
        addToast({ type: 'error', title: t('activityOperations.sportConflict.toasts.resolveFailed'), duration: 0 })
      }
    } finally {
      setLoading(false)
    }
  }

  if (!open) return null

  const selectionListClass = (key: string) =>
    selection?.key === key
      ? 'bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15 font-medium text-neutral-900 dark:text-neutral-100'
      : 'hover:bg-neutral-100 dark:hover:bg-neutral-800 text-neutral-700 dark:text-neutral-300'

  return (
    <ModalShell
      onClose={onClose}
      maxWidth="max-w-md"
      className="max-h-[92vh] w-[calc(100vw-2rem)] overflow-y-auto"
      ariaLabelledBy="sport-conflict-title"
    >
      <div className="space-y-4">
        {/* Header */}
        <div>
          <h2 id="sport-conflict-title" className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
            {t('activityOperations.sportConflict.title')}
          </h2>
          <p className="mt-1 text-sm text-neutral-600 dark:text-neutral-400">
            {bothGeneric
              ? t('activityOperations.sportConflict.noSportDetected')
              : t('activityOperations.sportConflict.description')}
          </p>
        </div>

        {hasSummary(effectiveActivity) && <ActivityPreviewSummary activity={effectiveActivity} />}

        {/* A non-selectable source tuple (e.g. a broad fallback without
            subtype) cannot be applied as is, so its card narrows the list to
            that sport family instead. */}
        <div className="grid grid-cols-2 gap-2">
          {sources &&
            !bothGeneric &&
            (['platform', 'file'] as const).map(side => {
              const selectable = isSelectableSportConflictSource(sources[side])
              return (
                <SportChoiceCard
                  key={side}
                  caption={importSourceLabel(
                    side === 'platform' ? conflict?.platform_source : conflict?.file_source,
                    t,
                  )}
                  sport={sportConflictTupleLabel(sources[side], language)}
                  hint={selectable ? undefined : t('activityOperations.sportConflict.chooseSpecificSport')}
                  disabled={loading}
                  selected={selectable ? selection?.key === side : undefined}
                  focused={selectable ? undefined : focusSide === side}
                  onClick={() => selectSource(side)}
                />
              )
            })}
          {currentTuple && (
            <SportChoiceCard
              className="col-span-2"
              caption={t('activityOperations.sportConflict.keepCurrent')}
              sport={sportConflictTupleLabel(currentTuple, language)}
              disabled={loading}
              selected={selection?.key === 'keep'}
              onClick={() => setSelection({ key: 'keep', tuple: null })}
            />
          )}
        </div>

        {/* Search */}
        <input
          ref={searchInputRef}
          type="text"
          placeholder={t('activityOperations.sportConflict.searchPlaceholder')}
          value={search}
          onChange={e => setSearch(e.target.value)}
          className="w-full px-3 py-2 rounded-lg bg-white dark:bg-neutral-800 border border-neutral-300 dark:border-neutral-600 text-sm text-neutral-900 dark:text-neutral-100 placeholder:text-neutral-400 dark:placeholder:text-neutral-500 focus:outline-none focus:ring-2 focus:ring-accent-DEFAULT"
        />

        {focusTuple && !search && (
          <div className="space-y-1 text-xs text-neutral-600 dark:text-neutral-400">
            <p>
              {t('activityOperations.sportConflict.nonSelectableHint', {
                sport: sportConflictTupleLabel(focusTuple, language),
              })}
            </p>
            {focusEntries && (
              <button
                type="button"
                onClick={() => setFocusSide(null)}
                className="cursor-pointer text-accent-DEFAULT hover:underline"
              >
                {t('activityOperations.sportConflict.showAllSports')}
              </button>
            )}
          </div>
        )}

        {/* Sport list */}
        <div
          ref={sportListRef}
          data-testid="sport-conflict-sport-list"
          className="space-y-0.5 max-h-48 overflow-y-auto"
        >
          {filtered.map(s => {
            const key = `sport:${s.sportType}:${s.subType}`
            return (
              <button
                key={key}
                type="button"
                disabled={loading}
                aria-pressed={selection?.key === key}
                onClick={() =>
                  setSelection({
                    key,
                    tuple: completeSportTuple(s.sportType, s.subType, { isVirtual: effectiveActivity.is_virtual }),
                  })
                }
                className={`w-full text-left px-3 py-1.5 rounded-lg text-sm cursor-pointer transition-colors disabled:opacity-50 disabled:cursor-not-allowed ${selectionListClass(key)}`}
              >
                <span>{s.displayLabel}</span>{' '}
                <span className="text-xs text-neutral-400 dark:text-neutral-500 ml-2">{s.category}</span>
              </button>
            )
          })}
        </div>

        {selection && chosenTuple && modifiers.length > 0 && (
          <div
            role="group"
            aria-label={t('activityOperations.sportConflict.modifiers')}
            className="flex flex-wrap items-center gap-2"
          >
            {modifiers.map(({ field, label }) => (
              <Pill
                key={field}
                role="checkbox"
                active={chosenTuple[field]}
                ariaChecked={chosenTuple[field]}
                disabled={loading}
                onClick={() => setSelection({ ...selection, tuple: { ...chosenTuple, [field]: !chosenTuple[field] } })}
              >
                {label}
              </Pill>
            ))}
          </div>
        )}

        {/* Footer */}
        <div className="sticky -bottom-6 -mx-6 -mb-6 flex justify-end gap-2 border-t border-neutral-200 bg-white px-6 pt-4 pb-6 dark:border-neutral-800 dark:bg-neutral-900">
          <button
            onClick={onClose}
            disabled={loading}
            className="cursor-pointer px-4 py-2 rounded-lg text-sm border border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800 transition-colors disabled:opacity-50 disabled:cursor-not-allowed"
          >
            {t('common.cancel')}
          </button>
          <button
            onClick={handleConfirm}
            disabled={loading || !selection}
            className="cursor-pointer px-4 py-2 rounded-lg text-sm font-medium bg-accent-DEFAULT hover:bg-accent-600 text-white transition-colors disabled:opacity-40 disabled:cursor-not-allowed"
          >
            {loading ? t('common.saving') : t('activityOperations.sportConflict.apply')}
          </button>
        </div>
      </div>
    </ModalShell>
  )
}
