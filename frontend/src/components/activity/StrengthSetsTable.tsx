import type { TFunction } from 'i18next'
import { useTranslation } from 'react-i18next'
import type { ActivitySet } from '@/api/types'
import { exerciseCategoryLabel } from '@/lib/exerciseCategories'
import { fmtDuration } from '@/lib/format'
import { isSupportedLanguage, localeForLanguage, FALLBACK_LANGUAGE } from '@/i18n/languages'
import { formatWeight as formatUnitWeight, type UnitSystem } from '@/lib/units'

// FIT `set_type`
const SET_TYPE_REST = 0
const SET_TYPE_ACTIVE = 1

function setTypeLabel(type: number | undefined, t: TFunction): string {
  if (type === SET_TYPE_ACTIVE) return t('activityDetail.strengthSets.workSet')
  if (type === SET_TYPE_REST) return t('activityDetail.strengthSets.rest')
  return t('activityDetail.strengthSets.typeNumber', { type: type ?? '?' })
}

const FIT_BASE_UNIT_POUND = 2

function importedWeightUnit(weightDisplayUnit: number | undefined): UnitSystem {
  return weightDisplayUnit === FIT_BASE_UNIT_POUND ? 'imperial' : 'metric'
}

function formatImportedWeight(
  weightKg: number | null | undefined,
  weightDisplayUnit: number | undefined,
  locale: string,
): string {
  if (weightKg == null) return '—'
  return formatUnitWeight(weightKg, { locale, units: importedWeightUnit(weightDisplayUnit) })
}

interface Props {
  sets: ActivitySet[]
}

export function StrengthSetsTable({ sets }: Props) {
  const { t, i18n } = useTranslation()
  const languageCode = i18n.resolvedLanguage ?? i18n.language
  const activeLanguage = isSupportedLanguage(languageCode) ? languageCode : FALLBACK_LANGUAGE
  const locale = localeForLanguage(activeLanguage)
  if (sets.length === 0) return null

  const groups: { label: string; sets: (ActivitySet & { index: number })[] }[] = []
  let currentLabel = ''
  let currentGroup: (ActivitySet & { index: number })[] = []

  sets.forEach((s, i) => {
    const exercise = exerciseCategoryLabel(s.exercise_categories?.[0], t)
    // A rest names no exercise of its own, so it stays in the block it interrupts.
    const staysInBlock = s.set_type === SET_TYPE_REST && currentGroup.length > 0
    const label = exercise ?? (staysInBlock ? currentLabel : t('activityDetail.strengthSets.unknown'))
    if (label !== currentLabel) {
      if (currentGroup.length > 0) groups.push({ label: currentLabel, sets: currentGroup })
      currentLabel = label
      currentGroup = []
    }
    currentGroup.push({ ...s, index: i + 1 })
  })
  if (currentGroup.length > 0) groups.push({ label: currentLabel, sets: currentGroup })

  return (
    <div className="rounded-xl border border-neutral-200 dark:border-neutral-800 overflow-hidden">
      <div className="px-4 py-3 bg-neutral-50 dark:bg-neutral-900/60 border-b border-neutral-200 dark:border-neutral-800">
        <h3 className="text-sm font-semibold text-neutral-700 dark:text-neutral-300">
          {t('activityDetail.strengthSets.title')}
        </h3>
      </div>
      <div className="divide-y divide-neutral-100 dark:divide-neutral-800">
        {groups.map(g => (
          <div key={g.sets[0].index} className="px-4 py-3">
            <div className="text-sm font-medium text-neutral-800 dark:text-neutral-200 mb-2">{g.label}</div>
            <table className="w-full text-sm">
              <thead>
                <tr className="text-xs text-neutral-500 dark:text-neutral-400">
                  <th className="text-left w-8">#</th>
                  <th className="text-left">{t('activityDetail.strengthSets.type')}</th>
                  <th className="text-right">{t('activityDetail.strengthSets.reps')}</th>
                  <th className="text-right">{t('activityDetail.strengthSets.weight')}</th>
                  <th className="text-right">{t('activityDetail.strengthSets.duration')}</th>
                </tr>
              </thead>
              <tbody>
                {g.sets.map(s => (
                  <tr key={s.index} className="text-neutral-700 dark:text-neutral-300">
                    <td className="tabular-nums">{s.index}</td>
                    <td>{setTypeLabel(s.set_type, t)}</td>
                    <td className="text-right tabular-nums">{s.repetitions ?? '—'}×</td>
                    <td className="text-right tabular-nums">
                      {formatImportedWeight(s.weight_kg, s.weight_display_unit, locale)}
                    </td>
                    <td className="text-right tabular-nums">
                      {s.duration_s != null ? fmtDuration(s.duration_s, 'short') : '—'}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ))}
      </div>
    </div>
  )
}
