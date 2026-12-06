import { useState, useMemo, useEffect, useEffectEvent, useRef } from 'react'
import { useTranslation } from 'react-i18next'
import type { Activity } from '@/api/types'
import { apiFetch } from '@/lib/auth'
import { throwOnApiResponse } from '@/api/client'
import { isInvalidSportTupleError, resolveSportConflict, type ResolveSportConflictPayload } from '@/api/sportConflict'
import { useToast } from '@/lib/toast'
import { CATEGORIES, SPORT_DEFS, getSportDef, normalizeSportTuple, sportDetailLabel } from '@/lib/sportTaxonomy'
import {
  isSelectableSportConflictSource,
  sportConflictSourcePayload,
  sportConflictSources,
  sportConflictTupleLabel,
  type SportConflictSide,
} from '@/lib/sportConflict'
import { ModalShell } from '@/components/ui/ModalShell'
import { localizeString, supportedLanguageFrom } from '@/i18n/localizedString'

/** Fields the dialog reads; a bare id with `sport_conflict_pending` makes it load the rest. */
export type SportConflictModalActivity = Pick<Activity, 'id'> &
  Partial<Pick<Activity, 'sport_type' | 'sub_type' | 'sport_conflict' | 'sport_conflict_pending'>>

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
  payload: ResolveSportConflictPayload | undefined
  label: string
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
  const sources = sportConflictSources(conflict)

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

  const payloadForSport = (sportType: string, subType = ''): ResolveSportConflictPayload => {
    const tuple = normalizeSportTuple(sportType, subType)
    return {
      sport_type: tuple.sportType,
      sub_type: tuple.subType || undefined,
      is_electric: tuple.modifiers.isElectric,
      is_indoor: tuple.modifiers.isIndoor,
    }
  }
  const selectSource = (side: SportConflictSide) => {
    if (!sources) return
    const tuple = sources[side]
    if (!isSelectableSportConflictSource(tuple)) {
      focusPicker(side)
      return
    }
    setFocusSide(null)
    setSelection({
      key: side,
      payload: sportConflictSourcePayload(tuple),
      label: sportConflictTupleLabel(tuple, language),
    })
  }

  const handleConfirm = async () => {
    if (!selection) return
    setLoading(true)
    try {
      await resolveSportConflict(activity.id, selection.payload)
      addToast({
        type: 'success',
        title: selection.payload
          ? t('activityOperations.sportConflict.toasts.updated')
          : t('activityOperations.sportConflict.toasts.resolved'),
      })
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

  const sourceLabel = (src: string) => {
    switch (src) {
      case 'strava':
        return 'Strava'
      case 'garmin':
        return 'Garmin'
      case 'komoot':
        return 'Komoot'
      case 'fit':
      case 'gpx':
      case 'tcx':
        return t(`activityOperations.sportConflict.sources.${src}`)
      default:
        return t('activityOperations.sportConflict.sources.unknown')
    }
  }

  const selectionButtonClass = (key: string) =>
    selection?.key === key
      ? 'bg-accent-DEFAULT text-white shadow-sm hover:bg-accent-600'
      : 'border border-accent-DEFAULT/35 bg-accent-DEFAULT/10 text-accent-DEFAULT hover:bg-accent-DEFAULT/20 dark:border-accent-DEFAULT/45 dark:bg-accent-DEFAULT/15 dark:text-accent-DEFAULT dark:hover:bg-accent-DEFAULT/25'

  const selectionListClass = (key: string) =>
    selection?.key === key
      ? 'bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15 text-neutral-900 dark:text-neutral-100'
      : 'hover:bg-neutral-100 dark:hover:bg-neutral-800 text-neutral-700 dark:text-neutral-300'

  return (
    <ModalShell onClose={onClose} maxWidth="max-w-md">
      <div className="space-y-4">
        {/* Header */}
        <div>
          <h2 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">
            {t('activityOperations.sportConflict.title')}
          </h2>
          <p className="mt-1 text-sm text-neutral-600 dark:text-neutral-400">
            {bothGeneric
              ? t('activityOperations.sportConflict.noSportDetected')
              : t('activityOperations.sportConflict.description')}
          </p>
          {effectiveActivity.sport_type && (
            <p className="mt-2 text-xs text-neutral-500 dark:text-neutral-500">
              {t('activityOperations.sportConflict.currentPrefix')}{' '}
              <span className="font-medium text-neutral-700 dark:text-neutral-300">
                {sportDetailLabel(effectiveActivity.sport_type, effectiveActivity.sub_type ?? null, language)}
              </span>
            </p>
          )}
        </div>

        {/* Conflict info cards */}
        {sources && !bothGeneric && (
          <div className="grid grid-cols-2 gap-3">
            {(['platform', 'file'] as const).map(side => (
              <div key={side} className="bg-neutral-100 dark:bg-neutral-800 rounded-lg p-3 text-center">
                <div className="text-xs text-neutral-500 dark:text-neutral-400 mb-1">
                  {sourceLabel((side === 'platform' ? conflict?.platform_source : conflict?.file_source) ?? '')}
                </div>
                <div className="text-sm font-medium text-neutral-900 dark:text-neutral-100">
                  {sportConflictTupleLabel(sources[side], language)}
                </div>
              </div>
            ))}
          </div>
        )}

        {/* Quick select buttons. A non-selectable source tuple (e.g. a broad
            fallback without subtype) cannot be applied as is, so its button
            narrows the picker to that sport family instead. */}
        {sources && !bothGeneric && (
          <div className="flex gap-2">
            {(['platform', 'file'] as const).map(side => {
              const selectable = isSelectableSportConflictSource(sources[side])
              return (
                <button
                  key={side}
                  type="button"
                  disabled={loading}
                  onClick={() => selectSource(side)}
                  className={`flex-1 px-3 py-2 rounded-lg text-sm cursor-pointer transition-colors disabled:opacity-50 disabled:cursor-not-allowed ${selectionButtonClass(side)}`}
                >
                  <span className="block">{sportConflictTupleLabel(sources[side], language)}</span>
                  {!selectable && (
                    <span className="block text-xs opacity-80">
                      {t('activityOperations.sportConflict.chooseSpecificSport')}
                    </span>
                  )}
                </button>
              )
            })}
          </div>
        )}

        {/* Search */}
        <input
          ref={searchInputRef}
          type="text"
          placeholder={t('activityOperations.sportConflict.searchPlaceholder')}
          value={search}
          onChange={e => setSearch(e.target.value)}
          className="w-full px-3 py-2 rounded-lg bg-white dark:bg-neutral-800 border border-neutral-300 dark:border-neutral-600 text-sm text-neutral-900 dark:text-neutral-100 placeholder:text-neutral-400 dark:placeholder:text-neutral-500 focus:outline-none focus:border-neutral-400 dark:focus:border-neutral-500"
        />

        {focusTuple && !search && (
          <div className="flex items-start justify-between gap-2 text-xs text-neutral-600 dark:text-neutral-400">
            <p>
              {t('activityOperations.sportConflict.nonSelectableHint', {
                sport: sportConflictTupleLabel(focusTuple, language),
              })}
            </p>
            {focusEntries && (
              <button
                type="button"
                onClick={() => setFocusSide(null)}
                className="shrink-0 cursor-pointer text-accent-DEFAULT hover:underline"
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
                disabled={loading}
                onClick={() =>
                  setSelection({ key, payload: payloadForSport(s.sportType, s.subType), label: s.displayLabel })
                }
                className={`w-full text-left px-3 py-1.5 rounded-lg text-sm cursor-pointer transition-colors disabled:opacity-50 disabled:cursor-not-allowed ${selectionListClass(key)}`}
              >
                <span>{s.displayLabel}</span>
                <span className="text-xs text-neutral-400 dark:text-neutral-500 ml-2">{s.category}</span>
              </button>
            )
          })}
        </div>

        {/* Footer */}
        <div className="flex items-center justify-between gap-3 pt-2 border-t border-neutral-200 dark:border-neutral-800">
          <button
            disabled={loading}
            onClick={() =>
              setSelection({
                key: 'keep',
                payload: undefined,
                label: t('activityOperations.sportConflict.keepImported'),
              })
            }
            className={`cursor-pointer px-3 py-2 rounded-lg text-sm transition-colors disabled:opacity-50 disabled:cursor-not-allowed border ${
              selection?.key === 'keep'
                ? 'ring-2 ring-accent-DEFAULT border-accent-DEFAULT/30 bg-accent-DEFAULT/10 dark:bg-accent-DEFAULT/15 text-neutral-900 dark:text-neutral-100'
                : 'border-neutral-200 dark:border-neutral-700 text-neutral-600 dark:text-neutral-300 hover:bg-neutral-100 dark:hover:bg-neutral-800'
            }`}
          >
            {t('activityOperations.sportConflict.keepImported')}
          </button>
          <div className="flex gap-2 shrink-0">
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
      </div>
    </ModalShell>
  )
}
