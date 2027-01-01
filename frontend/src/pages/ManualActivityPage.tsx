import { DictationTextarea } from '@/components/dictation/DictationTextarea'
import { useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { Link, useNavigate } from 'react-router-dom'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { createManualActivity } from '@/api/manualActivity'
import { fetchGear } from '@/api/gear'
import { gearAssignmentBlock, type GearAssignmentBlock } from '@/api/workshopGuard'
import GearAssignmentBlocked from '@/components/activity/GearAssignmentBlocked'
import { useDuplicateNameDetails } from '@/components/gear/workshop/equipmentNames'
import { fetchTags } from '@/api/tags'
import { invalidateAfterCountingChange } from '@/lib/countingInvalidation'
import { useSportColor, useSportPalette } from '@/lib/globalSportSettings'
import { resolveCategoryColor } from '@/lib/sportColors'
import { singleSportColor } from '@/lib/sportGroupColors'
import { CATEGORIES, SPORT_DEFS, manualActivitySportOptions, sportsInCategory } from '@/lib/sportTaxonomy'
import { localizeString, supportedLanguageFrom } from '@/i18n/localizedString'
import { useUser } from '@/providers/UserProvider'
import { useToast } from '@/lib/toast'
import { distanceFromDisplayValue, distanceInputUnit, elevationFromDisplayValue, elevationInputUnit } from '@/lib/units'
import Toggle from '@/components/Toggle'
import type { Gear } from '@/api/types'
import type { Tag } from '@/api/tags'

// ── Helpers ──────────────────────────────────────────────────────────────────

function parseDuration(h: string, m: string, s: string): number {
  return (parseInt(h) || 0) * 3600 + (parseInt(m) || 0) * 60 + (parseInt(s) || 0)
}

const RPE_COLORS: Record<number, string> = {
  1: '#22c55e',
  2: '#4ade80',
  3: '#86efac',
  4: '#fde047',
  5: '#facc15',
  6: '#fb923c',
  7: '#f97316',
  8: '#ef4444',
  9: '#dc2626',
  10: '#991b1b',
}

const FEEL_OPTIONS = [
  { value: 0, emoji: '😫', labelKey: 'manualActivity.feel.exhausted' },
  { value: 1, emoji: '😕', labelKey: 'manualActivity.feel.bad' },
  { value: 2, emoji: '😐', labelKey: 'manualActivity.feel.neutral' },
  { value: 3, emoji: '🙂', labelKey: 'manualActivity.feel.good' },
  { value: 4, emoji: '😄', labelKey: 'manualActivity.feel.great' },
]

// ── Component ─────────────────────────────────────────────────────────────────

export default function ManualActivityPage() {
  const getSportColor = useSportColor()
  const palette = useSportPalette()
  const { t, i18n } = useTranslation()
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const { addToast } = useToast()
  const { units } = useUser()
  const language = supportedLanguageFrom(i18n.language)

  // ── Form state ──────────────────────────────────────────────────────────────
  const [sportType, setSportType] = useState('running')
  const [subType, setSubType] = useState('')
  const [title, setTitle] = useState('')
  const [description, setDescription] = useState('')

  // Datum/Uhrzeit: default = heute, aktuelle Stunde
  const [date, setDate] = useState(() => new Date().toISOString().slice(0, 10))
  const [time, setTime] = useState(() => {
    const now = new Date()
    return `${String(now.getHours()).padStart(2, '0')}:${String(now.getMinutes()).padStart(2, '0')}`
  })

  // Duration in h / min / s
  const [durH, setDurH] = useState('0')
  const [durM, setDurM] = useState('30')
  const [durS, setDurS] = useState('0')

  const [distance, setDistance] = useState('')
  const [elevGain, setElevGain] = useState('')
  const [elevLoss, setElevLoss] = useState('')

  // Rechte Spalte
  const [selectedTags, setSelectedTags] = useState<string[]>([])
  const [gearId, setGearId] = useState('')
  // The refused choice stays explained until another gear is chosen or the form is sent again.
  const [gearBlock, setGearBlock] = useState<GearAssignmentBlock>()
  const gearSelect = useRef<HTMLSelectElement>(null)
  const [isElectric, setIsElectric] = useState(false)
  const [isVirtual, setIsVirtual] = useState(false)
  const [rpe, setRpe] = useState<number | null>(null)
  const [feel, setFeel] = useState<number | null>(null)

  const [submitting, setSubmitting] = useState(false)

  // ── Data queries ────────────────────────────────────────────────────────────
  const { data: gearList = [] } = useQuery<Gear[]>({
    queryKey: ['gear', 'active'],
    queryFn: () => fetchGear('active'),
  })
  const nameDetails = useDuplicateNameDetails(gearList, gearList)

  const { data: tagList = [] } = useQuery<Tag[]>({
    queryKey: ['tags'],
    queryFn: fetchTags,
  })

  // ── Derived ─────────────────────────────────────────────────────────────────
  const selectedSportDef = SPORT_DEFS.find(d => d.sportType === sportType)
  const manualSports = manualActivitySportOptions()
  const hasElectricAssistToggle = selectedSportDef?.categoryKey === 'bike'
  const distanceUnit = distanceInputUnit(units)
  const elevationUnit = elevationInputUnit(units)
  const elevationStep = units === 'imperial' ? 'any' : '1'

  function handleSportChange(newSport: string) {
    const nextDef = SPORT_DEFS.find(d => d.sportType === newSport)
    setSportType(newSport)
    setSubType(nextDef?.selectable === false ? (nextDef.subTypes.find(st => st.selectable)?.subType ?? '') : '')
    if (nextDef?.categoryKey !== 'bike') {
      setIsElectric(false)
    }
  }

  function toggleTag(tagId: string) {
    setSelectedTags(prev => (prev.includes(tagId) ? prev.filter(id => id !== tagId) : [...prev, tagId]))
  }

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault()

    const elapsedTimeS = parseDuration(durH, durM, durS)
    if (elapsedTimeS <= 0) {
      addToast({
        type: 'error',
        title: t('manualActivity.toasts.durationMissingTitle'),
        message: t('manualActivity.toasts.durationMissingMessage'),
      })
      return
    }
    if (selectedSportDef?.selectable === false && !subType) {
      addToast({
        type: 'error',
        title: t('manualActivity.toasts.subTypeMissingTitle'),
        message: t('manualActivity.toasts.subTypeMissingMessage'),
      })
      return
    }

    // Combine date + time → RFC3339 in local timezone
    const startedAt = new Date(`${date}T${time}:00`).toISOString()

    setSubmitting(true)
    setGearBlock(undefined)
    try {
      const result = await createManualActivity({
        sport_type: sportType,
        sub_type: subType || undefined,
        title: title || undefined,
        description: description || undefined,
        started_at: startedAt,
        elapsed_time_s: elapsedTimeS,
        distance_m: distance ? distanceFromDisplayValue(parseFloat(distance), units) : undefined,
        elevation_gain_m: elevGain ? elevationFromDisplayValue(parseFloat(elevGain), units) : undefined,
        elevation_loss_m: elevLoss ? elevationFromDisplayValue(parseFloat(elevLoss), units) : undefined,
        tags: selectedTags.length ? selectedTags : undefined,
        gear_id: gearId || undefined,
        is_electric: isElectric || undefined,
        is_virtual: isVirtual || undefined,
        workout_rpe: rpe ?? undefined,
        workout_feel: feel ?? undefined,
      })
      invalidateAfterCountingChange(queryClient)
      addToast({ type: 'success', title: t('manualActivity.toasts.created') })
      navigate(`/activities/${result.id}`)
    } catch (error) {
      const block = gearAssignmentBlock(error)
      if (block) {
        setGearBlock(block)
        gearSelect.current?.focus()
        return
      }
      addToast({ type: 'error', title: t('common.error'), message: t('manualActivity.toasts.createFailed') })
    } finally {
      setSubmitting(false)
    }
  }

  // ── Render ──────────────────────────────────────────────────────────────────

  return (
    <div className="min-h-screen bg-white text-neutral-900 dark:bg-neutral-950 dark:text-neutral-100">
      {/* Header */}
      <div className="border-b border-neutral-200 bg-neutral-50 px-4 py-4 dark:border-neutral-800 dark:bg-neutral-900">
        <div className="mx-auto max-w-5xl flex items-center gap-4">
          <Link
            to="/activities"
            className="flex items-center gap-1.5 text-sm text-neutral-500 transition-colors hover:text-neutral-700 dark:text-neutral-400 dark:hover:text-neutral-200"
          >
            <svg className="h-4 w-4" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
              <path strokeLinecap="round" strokeLinejoin="round" d="M15 19l-7-7 7-7" />
            </svg>
            {t('common.back')}
          </Link>
          <h1 className="text-lg font-semibold text-neutral-900 dark:text-neutral-100">{t('manualActivity.title')}</h1>
        </div>
      </div>

      {/* Form */}
      <form onSubmit={handleSubmit} className="mx-auto max-w-5xl px-4 py-6">
        <div className="grid grid-cols-1 gap-6 md:grid-cols-2">
          {/* ── Linke Spalte ─────────────────────────────────────────────────── */}
          <div className="flex flex-col gap-5">
            {/* Sport — category picker */}
            <fieldset>
              <legend className="mb-2 text-sm font-medium text-neutral-700 dark:text-neutral-300">
                {t('manualActivity.fields.sport')}
              </legend>
              <div className="overflow-hidden rounded-lg border border-neutral-200 bg-neutral-50 dark:border-neutral-700 dark:bg-neutral-900">
                {CATEGORIES.map(cat => {
                  const sports = manualSports.filter(s => s.categoryKey === cat.key)
                  if (!sports.length) return null
                  return (
                    <details key={cat.key} open={sports.some(s => s.sportType === sportType)}>
                      <summary
                        className="flex cursor-pointer select-none items-center gap-2 border-l-[3px] px-3 py-2.5 text-sm font-medium text-neutral-700 transition-colors hover:bg-neutral-100 dark:text-neutral-300 dark:hover:bg-neutral-800"
                        style={{
                          borderLeftColor: singleSportColor(
                            sportsInCategory(cat.key),
                            getSportColor,
                            resolveCategoryColor(palette, cat.key, cat.color),
                          ),
                        }}
                      >
                        <span className="flex-1">{localizeString(cat.labels, language) || cat.label}</span>
                        <svg
                          className="h-4 w-4 text-neutral-400 transition-transform group-open:rotate-180 dark:text-neutral-500"
                          fill="none"
                          viewBox="0 0 24 24"
                          stroke="currentColor"
                          strokeWidth={2}
                        >
                          <path strokeLinecap="round" strokeLinejoin="round" d="M19 9l-7 7-7-7" />
                        </svg>
                      </summary>
                      <div className="flex flex-wrap gap-1.5 px-3 py-2 bg-neutral-100/80 dark:bg-neutral-950/50">
                        {sports.map(s => (
                          <button
                            key={s.sportType}
                            type="button"
                            onClick={() => handleSportChange(s.sportType)}
                            className={[
                              'cursor-pointer rounded-full px-3 py-1 text-xs font-medium transition-colors',
                              sportType === s.sportType
                                ? 'bg-accent-DEFAULT text-white'
                                : 'bg-neutral-200 text-neutral-700 hover:bg-neutral-300 dark:bg-neutral-800 dark:text-neutral-300 dark:hover:bg-neutral-700',
                            ].join(' ')}
                          >
                            {localizeString(s.labels, language) || s.label}
                          </button>
                        ))}
                      </div>
                    </details>
                  )
                })}
              </div>
            </fieldset>

            {/* SubType — nur wenn SubTypes vorhanden */}
            {selectedSportDef && selectedSportDef.subTypes.length > 0 && (
              <div>
                <label className="mb-1.5 block text-sm font-medium text-neutral-600 dark:text-neutral-300">
                  {t('manualActivity.fields.subType')}
                </label>
                <select
                  value={subType}
                  onChange={e => setSubType(e.target.value)}
                  className="w-full rounded-lg border border-neutral-300 bg-white px-3 py-2 text-sm text-neutral-900 focus:border-accent-DEFAULT focus:outline-none dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-100"
                >
                  {selectedSportDef.selectable && <option value="">{t('manualActivity.none')}</option>}
                  {selectedSportDef.subTypes
                    .filter(st => st.selectable)
                    .map(st => (
                      <option key={st.subType} value={st.subType}>
                        {localizeString(st.labels, language) || st.label}
                      </option>
                    ))}
                </select>
              </div>
            )}

            {/* Datum + Uhrzeit */}
            <div className="grid grid-cols-2 gap-3">
              <div>
                <label className="mb-1.5 block text-sm font-medium text-neutral-600 dark:text-neutral-300">
                  {t('manualActivity.fields.date')}
                </label>
                <input
                  type="date"
                  value={date}
                  onChange={e => setDate(e.target.value)}
                  required
                  className="w-full rounded-lg border border-neutral-300 bg-white px-3 py-2 text-sm text-neutral-900 focus:border-accent-DEFAULT focus:outline-none dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-100"
                />
              </div>
              <div>
                <label className="mb-1.5 block text-sm font-medium text-neutral-600 dark:text-neutral-300">
                  {t('manualActivity.fields.time')}
                </label>
                <input
                  type="time"
                  value={time}
                  onChange={e => setTime(e.target.value)}
                  required
                  className="w-full rounded-lg border border-neutral-300 bg-white px-3 py-2 text-sm text-neutral-900 focus:border-accent-DEFAULT focus:outline-none dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-100"
                />
              </div>
            </div>

            {/* Duration */}
            <div>
              <label className="mb-1.5 block text-sm font-medium text-neutral-600 dark:text-neutral-300">
                {t('manualActivity.fields.duration')}
              </label>
              <div className="flex items-center gap-2">
                <div className="flex-1">
                  <input
                    type="number"
                    min="0"
                    value={durH}
                    onChange={e => setDurH(e.target.value)}
                    placeholder="0"
                    className="w-full rounded-lg border border-neutral-300 bg-white px-3 py-2 text-sm text-neutral-900 focus:border-accent-DEFAULT focus:outline-none dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-100"
                  />
                  <p className="mt-0.5 text-center text-xs text-neutral-500">h</p>
                </div>
                <span className="text-neutral-500 text-lg pb-4">:</span>
                <div className="flex-1">
                  <input
                    type="number"
                    min="0"
                    max="59"
                    value={durM}
                    onChange={e => setDurM(e.target.value)}
                    placeholder="0"
                    className="w-full rounded-lg border border-neutral-300 bg-white px-3 py-2 text-sm text-neutral-900 focus:border-accent-DEFAULT focus:outline-none dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-100"
                  />
                  <p className="mt-0.5 text-center text-xs text-neutral-500">min</p>
                </div>
                <span className="text-neutral-500 text-lg pb-4">:</span>
                <div className="flex-1">
                  <input
                    type="number"
                    min="0"
                    max="59"
                    value={durS}
                    onChange={e => setDurS(e.target.value)}
                    placeholder="0"
                    className="w-full rounded-lg border border-neutral-300 bg-white px-3 py-2 text-sm text-neutral-900 focus:border-accent-DEFAULT focus:outline-none dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-100"
                  />
                  <p className="mt-0.5 text-center text-xs text-neutral-500">
                    {t('manualActivity.units.secondsShort')}
                  </p>
                </div>
              </div>
            </div>

            {/* Distance */}
            <div>
              <label className="mb-1.5 block text-sm font-medium text-neutral-600 dark:text-neutral-300">
                {t('manualActivity.fields.distance')}{' '}
                <span className="text-neutral-500 font-normal">{t('manualActivity.optional')}</span>
              </label>
              <div className="relative">
                <input
                  type="number"
                  min="0"
                  step="0.01"
                  value={distance}
                  onChange={e => setDistance(e.target.value)}
                  placeholder="0.0"
                  className="w-full rounded-lg border border-neutral-300 bg-white px-3 py-2 pr-12 text-sm text-neutral-900 focus:border-accent-DEFAULT focus:outline-none dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-100"
                />
                <span className="absolute right-3 top-1/2 -translate-y-1/2 text-sm text-neutral-500">
                  {distanceUnit}
                </span>
              </div>
            </div>

            {/* Elevation */}
            <div className="grid grid-cols-2 gap-3">
              <div>
                <label className="mb-1.5 block text-sm font-medium text-neutral-600 dark:text-neutral-300">
                  {t('manualActivity.fields.ascent')}{' '}
                  <span className="text-neutral-500 font-normal">{t('manualActivity.optional')}</span>
                </label>
                <div className="relative">
                  <input
                    type="number"
                    min="0"
                    step={elevationStep}
                    value={elevGain}
                    onChange={e => setElevGain(e.target.value)}
                    placeholder="0"
                    className="w-full rounded-lg border border-neutral-300 bg-white px-3 py-2 pr-8 text-sm text-neutral-900 focus:border-accent-DEFAULT focus:outline-none dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-100"
                  />
                  <span className="absolute right-3 top-1/2 -translate-y-1/2 text-xs text-neutral-500">
                    {elevationUnit}
                  </span>
                </div>
              </div>
              <div>
                <label className="mb-1.5 block text-sm font-medium text-neutral-600 dark:text-neutral-300">
                  {t('manualActivity.fields.descent')}{' '}
                  <span className="text-neutral-500 font-normal">{t('manualActivity.optional')}</span>
                </label>
                <div className="relative">
                  <input
                    type="number"
                    min="0"
                    step={elevationStep}
                    value={elevLoss}
                    onChange={e => setElevLoss(e.target.value)}
                    placeholder="0"
                    className="w-full rounded-lg border border-neutral-300 bg-white px-3 py-2 pr-8 text-sm text-neutral-900 focus:border-accent-DEFAULT focus:outline-none dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-100"
                  />
                  <span className="absolute right-3 top-1/2 -translate-y-1/2 text-xs text-neutral-500">
                    {elevationUnit}
                  </span>
                </div>
              </div>
            </div>

            {/* Titel */}
            <div>
              <label className="mb-1.5 block text-sm font-medium text-neutral-600 dark:text-neutral-300">
                {t('manualActivity.fields.activityTitle')}{' '}
                <span className="text-neutral-500 font-normal">{t('manualActivity.optional')}</span>
              </label>
              <input
                type="text"
                value={title}
                onChange={e => setTitle(e.target.value)}
                placeholder={t('manualActivity.placeholders.title')}
                maxLength={200}
                className="w-full rounded-lg border border-neutral-300 bg-white px-3 py-2 text-sm text-neutral-900 placeholder-neutral-400 focus:border-accent-DEFAULT focus:outline-none dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-100 dark:placeholder-neutral-600"
              />
            </div>

            {/* Beschreibung */}
            <div>
              <label className="mb-1.5 block text-sm font-medium text-neutral-600 dark:text-neutral-300">
                {t('manualActivity.fields.description')}{' '}
                <span className="text-neutral-500 font-normal">{t('manualActivity.optional')}</span>
              </label>
              <DictationTextarea
                value={description}
                onChange={e => setDescription(e.target.value)}
                placeholder={t('manualActivity.placeholders.description')}
                rows={4}
                className="w-full resize-none rounded-lg border border-neutral-300 bg-white px-3 py-2 text-sm text-neutral-900 placeholder-neutral-400 focus:border-accent-DEFAULT focus:outline-none dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-100 dark:placeholder-neutral-600"
              />
            </div>
          </div>

          {/* ── Rechte Spalte ────────────────────────────────────────────────── */}
          <div className="flex flex-col gap-5">
            {/* Tags */}
            <div>
              <label className="mb-2 block text-sm font-medium text-neutral-600 dark:text-neutral-300">
                {t('manualActivity.fields.tags')}{' '}
                <span className="text-neutral-500 font-normal">{t('manualActivity.optional')}</span>
              </label>
              {tagList.length === 0 ? (
                <p className="text-sm text-neutral-500">{t('manualActivity.emptyTags')}</p>
              ) : (
                <div className="flex flex-wrap gap-1.5">
                  {tagList.map(tag => {
                    const selected = selectedTags.includes(tag.id)
                    return (
                      <button
                        key={tag.id}
                        type="button"
                        onClick={() => toggleTag(tag.id)}
                        className={[
                          'cursor-pointer rounded-full px-3 py-1 text-xs font-medium transition-all',
                          selected
                            ? 'ring-2 ring-white/30 ring-offset-1 ring-offset-white dark:ring-offset-neutral-950'
                            : 'opacity-70 hover:opacity-100',
                        ].join(' ')}
                        style={{
                          backgroundColor: tag.color,
                          color: tag.text_color,
                        }}
                      >
                        {tag.name}
                      </button>
                    )
                  })}
                </div>
              )}
            </div>

            {/* Gear */}
            <div>
              <label
                htmlFor="manual-activity-gear"
                className="mb-1.5 block text-sm font-medium text-neutral-600 dark:text-neutral-300"
              >
                {t('manualActivity.fields.gear')}{' '}
                <span className="text-neutral-500 font-normal">{t('manualActivity.optional')}</span>
              </label>
              <select
                ref={gearSelect}
                id="manual-activity-gear"
                value={gearId}
                onChange={e => {
                  setGearId(e.target.value)
                  setGearBlock(undefined)
                }}
                aria-invalid={!!gearBlock}
                aria-describedby={gearBlock ? 'manual-activity-gear-blocked' : undefined}
                className="w-full rounded-lg border border-neutral-300 bg-white px-3 py-2 text-sm text-neutral-900 focus:border-accent-DEFAULT focus:outline-none dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-100"
              >
                <option value="">{t('manualActivity.none')}</option>
                {gearList.map(gear => (
                  <option key={gear.id} value={gear.id}>
                    {[gear.name, nameDetails.get(gear.id)].filter(Boolean).join(' · ')}
                  </option>
                ))}
              </select>
              {gearBlock && (
                <div
                  id="manual-activity-gear-blocked"
                  role="alert"
                  className="mt-2 rounded-lg bg-red-50 px-3 py-2 text-sm text-red-700 dark:bg-red-950/30 dark:text-red-300"
                >
                  <GearAssignmentBlocked
                    block={gearBlock}
                    gearId={gearId}
                    name={gearList.find(gear => gear.id === gearId)?.name ?? ''}
                    newTab
                  />
                </div>
              )}
            </div>

            {/* Electric-assist toggle — currently only for bike sports */}
            {hasElectricAssistToggle && (
              <div className="flex items-center justify-between rounded-lg border border-neutral-200 bg-neutral-50 px-4 py-3 dark:border-neutral-700 dark:bg-neutral-900">
                <div>
                  <p className="text-sm font-medium text-neutral-800 dark:text-neutral-200">
                    {t('manualActivity.fields.electricAssist')}
                  </p>
                  <p className="text-xs text-neutral-500">{t('manualActivity.hints.electricAssist')}</p>
                </div>
                <Toggle
                  checked={isElectric}
                  onChange={v => setIsElectric(v)}
                  aria-label={t('manualActivity.fields.electricAssist')}
                />
              </div>
            )}

            {/* Virtuell Toggle */}
            <div className="flex items-center justify-between rounded-lg border border-neutral-200 bg-neutral-50 px-4 py-3 dark:border-neutral-700 dark:bg-neutral-900">
              <div>
                <p className="text-sm font-medium text-neutral-800 dark:text-neutral-200">
                  {t('manualActivity.fields.virtual')}
                </p>
                <p className="text-xs text-neutral-500">{t('manualActivity.hints.virtual')}</p>
              </div>
              <Toggle
                checked={isVirtual}
                onChange={v => setIsVirtual(v)}
                aria-label={t('manualActivity.fields.virtual')}
              />
            </div>

            {/* RPE Slider */}
            <div>
              <div className="mb-2 flex items-center justify-between">
                <label className="text-sm font-medium text-neutral-600 dark:text-neutral-300">
                  {t('manualActivity.fields.rpe')}{' '}
                  <span className="text-neutral-500 font-normal">{t('manualActivity.optional')}</span>
                </label>
                {rpe !== null && (
                  <span className="text-sm font-bold tabular-nums" style={{ color: RPE_COLORS[rpe] }}>
                    {rpe} / 10
                  </span>
                )}
              </div>
              <div className="rounded-lg border border-neutral-200 bg-neutral-50 px-4 py-3 dark:border-neutral-700 dark:bg-neutral-900">
                <input
                  type="range"
                  min={1}
                  max={10}
                  step={1}
                  value={rpe ?? 5}
                  onChange={e => setRpe(parseInt(e.target.value))}
                  className="w-full cursor-pointer"
                  style={{ accentColor: rpe !== null ? RPE_COLORS[rpe] : 'var(--color-accent-DEFAULT, #f97316)' }}
                />
                <div className="mt-1.5 flex justify-between text-xs text-neutral-600">
                  <span>1</span>
                  <span>5</span>
                  <span>10</span>
                </div>
                {rpe === null && (
                  <p
                    className="mt-1 cursor-pointer text-center text-xs text-neutral-500 hover:text-neutral-700 dark:text-neutral-600 dark:hover:text-neutral-400"
                    onClick={() => setRpe(5)}
                  >
                    {t('manualActivity.rpe.setHint')}
                  </p>
                )}
                {rpe !== null && (
                  <div className="mt-2 flex justify-end">
                    <button
                      type="button"
                      onClick={() => setRpe(null)}
                      className="cursor-pointer text-xs text-neutral-500 transition-colors hover:text-neutral-700 dark:text-neutral-600 dark:hover:text-neutral-400"
                    >
                      {t('common.reset')}
                    </button>
                  </div>
                )}
              </div>
            </div>

            {/* Feel Emoji-Buttons */}
            <div>
              <label className="mb-2 block text-sm font-medium text-neutral-600 dark:text-neutral-300">
                {t('manualActivity.fields.feel')}{' '}
                <span className="text-neutral-500 font-normal">{t('manualActivity.optional')}</span>
              </label>
              <div className="flex gap-2 rounded-lg border border-neutral-200 bg-neutral-50 px-3 py-3 dark:border-neutral-700 dark:bg-neutral-900">
                {FEEL_OPTIONS.map(opt => (
                  <button
                    key={opt.value}
                    type="button"
                    title={t(opt.labelKey)}
                    onClick={() => setFeel(feel === opt.value ? null : opt.value)}
                    className={[
                      'cursor-pointer flex flex-1 flex-col items-center gap-1 rounded-lg py-2 text-xl transition-all',
                      feel === opt.value
                        ? 'bg-accent-DEFAULT/20 ring-1 ring-accent-DEFAULT'
                        : 'opacity-60 hover:bg-neutral-200 hover:opacity-100 dark:hover:bg-neutral-800',
                    ].join(' ')}
                  >
                    <span>{opt.emoji}</span>
                    <span className="text-xs text-neutral-500 hidden sm:block">{t(opt.labelKey)}</span>
                  </button>
                ))}
              </div>
            </div>

            {/* Spacer + Submit */}
            <div className="flex-1" />
            <button
              type="submit"
              disabled={submitting}
              className="w-full rounded-lg bg-accent-DEFAULT px-4 py-3 text-sm font-semibold text-white transition-colors hover:bg-accent-600 cursor-pointer disabled:cursor-not-allowed disabled:opacity-50"
            >
              {submitting ? t('common.saving') : t('manualActivity.create')}
            </button>
          </div>
        </div>
      </form>
    </div>
  )
}
