import type { TFunction } from 'i18next'
import { importReasonLabel, isImportReason } from '@/lib/importDiagnostics'
import type { CategoryStats, ConflictStrategy } from '@/api/importWizard'
import { fmtTimeSeconds } from '@/lib/format'

function safeBackendIdentifier(value: string): string {
  return /^[A-Za-z0-9_.:-]+$/.test(value) ? value : 'unknown'
}

const KOMOOT_PHASE_KEYS = new Set(['login', 'scan', 'config', 'import'])
const IMPORT_CATEGORY_KEYS = new Set([
  'activities',
  'gear',
  'profile',
  'privacy_zones',
  'media',
  'health',
  'monitoring',
  'parts',
  'courses',
  'routes',
])

const PROGRESS_PATTERN = /^(?:([a-z_]+): )?([1-9]\d{0,8}\/[1-9]\d{0,8})$/

export interface KomootImportSelection {
  importRecorded: boolean
  importPlanned: boolean
  importPhotos: boolean
}

export function komootSelectionUnit(
  selection: KomootImportSelection,
  t: TFunction,
): { singular: string; plural: string } {
  if (selection.importPlanned && !selection.importRecorded && !selection.importPhotos) {
    return {
      singular: t('importsPage.komoot.units.route_one'),
      plural: t('importsPage.komoot.units.route_other'),
    }
  }
  if (selection.importRecorded && !selection.importPlanned && !selection.importPhotos) {
    return {
      singular: t('importsPage.komoot.units.activity_one'),
      plural: t('importsPage.komoot.units.activity_other'),
    }
  }
  return {
    singular: t('importsPage.komoot.units.entry_one'),
    plural: t('importsPage.komoot.units.entry_other'),
  }
}

export function komootProgressLabel(
  current: number,
  total: number,
  selection: KomootImportSelection,
  t: TFunction,
): string {
  const unit = komootSelectionUnit(selection, t)
  return `${unit.singular} ${current} / ${total}`
}

export function komootCompletionLog(importedCount: number, selection: KomootImportSelection, t: TFunction): string {
  if (importedCount <= 0) return t('importsPage.komoot.log.completedEmpty')
  const unit = komootSelectionUnit(selection, t)
  return t('importsPage.komoot.log.completedImported', { count: importedCount, unit: unit.plural })
}

export function komootAvailabilityText(selection: KomootImportSelection, t: TFunction): string {
  if (selection.importPlanned && !selection.importRecorded && !selection.importPhotos) {
    return t('importsPage.komoot.availability.routes')
  }
  if (selection.importRecorded && !selection.importPlanned && !selection.importPhotos) {
    return t('importsPage.komoot.availability.activities')
  }
  return t('importsPage.komoot.availability.activitiesAndRoutes')
}

export function komootPhaseLabel(phase: string | null | undefined, t: TFunction): string {
  if (!phase) return ''
  return KOMOOT_PHASE_KEYS.has(phase) ? t(`importsPage.komoot.phases.${phase}`) : t('importsPage.komoot.phases.unknown')
}

export function formatTimestamp(d: Date, language = 'de'): string {
  return fmtTimeSeconds(d, undefined, language)
}

export function importCategoryLabel(cat: string, t: TFunction): string {
  const safeCategory = safeBackendIdentifier(cat)
  return IMPORT_CATEGORY_KEYS.has(safeCategory)
    ? t(`importsPage.categories.${safeCategory}`)
    : t('importsPage.categories.unknown')
}

export function importFoundLabel({ found, kinds = [], unreadable }: CategoryStats, t: TFunction): string {
  if (unreadable && found === 0) return t('importsPage.unreadable')
  return [
    t('importsPage.found', { count: found }),
    ...kinds.map(kind => t('importsPage.foundKind', { kind: importCategoryLabel(kind.kind, t), count: kind.found })),
    ...(unreadable ? [t('importsPage.partlyUnreadable')] : []),
  ].join(' · ')
}

export function importJobStatusLabel(status: string | null | undefined, t: TFunction): string {
  switch (status) {
    case 'completed':
      return t('importsPage.status.completed')
    case 'failed':
      return t('importsPage.status.failed')
    case 'queued':
    case 'pending':
      return t('importsPage.status.queued')
    case 'running':
    case null:
    case undefined:
      return t('importsPage.status.running')
    default:
      return t('importsPage.status.unknown')
  }
}

export function importCurrentModuleLabel(module: string, t: TFunction): string {
  const match = PROGRESS_PATTERN.exec(module)
  if (match && !match[1]) return match[2]
  const category = match?.[1] ?? module
  const label = importCategoryLabel(category, t)
  return t('importsPage.currentModule', {
    module: match && IMPORT_CATEGORY_KEYS.has(category) ? `${label} (${match[2]})` : label,
  })
}

// The module, item subtype and field are independently allowlisted. Only
// bounded numeric positions and recognized file formats are shown verbatim.
const ITEM =
  /^([a-z_]+(?: (?!file |row |record )[a-z_]+)?)(?: file ([1-9]\d{0,8}))?(?: (?:(row|record) )?([1-9]\d{0,8}))?(?: \(([a-z0-9_]+)\))?$/
const FORMATS = new Set(
  'fit gpx tcx csv json zip jpg jpeg png gif webp tiff tif heic heif avif jxl mp4 m4v mov avi mkv webm'.split(' '),
)
const BASE_ITEMS = new Set([
  'activity',
  'monitoring',
  'gear',
  'profile',
  'course',
  'courses',
  'route',
  'media',
  'privacy zone',
  'health',
])
const ITEM_LABELS = new Map([
  ['activity gear', 'activityGear'],
  ['activity summary', 'activitySummary'],
  ['gear bike', 'bike'],
  ['gear shoes', 'shoes'],
  ['gear component', 'component'],
  ['health uds', 'uds'],
  ['health sleep', 'sleep'],
  ['health weight', 'weight'],
  ['health hrv', 'hrv'],
  ['health stress', 'stress'],
  ['health spo2', 'spo2'],
  ['health blood_pressure', 'bloodPressure'],
  ['health readiness', 'readiness'],
  ['health training_load', 'trainingLoad'],
  ['health fitness_age', 'fitnessAge'],
  ['health hydration', 'hydration'],
])
const FIELD_LABELS = new Map([
  ['sleep_start', 'sleepStart'],
  ['sleep_end', 'sleepEnd'],
  ['start_time', 'startTime'],
  ['measured_at', 'measuredAt'],
])

export function importJobErrorLabel(message: string, t: TFunction): string {
  const match = /^([a-z_]+)(?:\/([^:]+))?: (.+)$/.exec(message)
  if (!match || !IMPORT_CATEGORY_KEYS.has(match[1])) return importReasonLabel(message, t)
  const [, category, item, reason] = match
  if (!isImportReason(reason)) return importReasonLabel(undefined, t)
  const labels = [importCategoryLabel(category, t)]
  if (item) {
    const parts = ITEM.exec(item)
    if (!parts) return importReasonLabel(undefined, t)
    const [, name, file, position, index, format] = parts
    const subtype = ITEM_LABELS.get(name)
    if (!subtype && !BASE_ITEMS.has(name)) return importReasonLabel(undefined, t)
    const field = FIELD_LABELS.get(format)
    if (format && format !== 'unknown' && !field && !FORMATS.has(format)) return importReasonLabel(undefined, t)
    if (subtype) labels.push(t(`importsPage.diagnostics.${subtype}`))
    if (file) labels.push(t('importsPage.diagnostics.file', { index: file }))
    if (index) labels.push(t(`importsPage.diagnostics.${position ?? 'item'}`, { index }))
    if (format && FORMATS.has(format)) labels.push(format.toUpperCase())
    if (field) labels.push(t(`importsPage.diagnostics.${field}`))
  }
  return t('importsPage.diagnostics.context', {
    contextLabel: labels.join(' · '),
    reason: importReasonLabel(reason, t),
  })
}

export function importConflictStrategyOptions(
  t: TFunction,
  context: 'import' | 'settings' = 'import',
): Array<{ value: ConflictStrategy; label: string; desc: string }> {
  return [
    {
      value: 'enrich_missing',
      label:
        context === 'settings'
          ? t('settingsPage.import.conflict.enrichMissingRecommended')
          : t('importsPage.conflict.enrichMissing.label'),
      desc: t('importsPage.conflict.enrichMissing.desc'),
    },
    {
      value: 'replace_all',
      label:
        context === 'settings'
          ? t('settingsPage.import.conflict.replaceAlways')
          : t('importsPage.conflict.replaceAll.label'),
      desc: t('importsPage.conflict.replaceAll.desc'),
    },
    {
      value: 'skip',
      label:
        context === 'settings' ? t('settingsPage.import.conflict.skipAlways') : t('importsPage.conflict.skip.label'),
      desc: t('importsPage.conflict.skip.desc'),
    },
  ]
}
