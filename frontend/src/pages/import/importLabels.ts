import type { TFunction } from 'i18next'
import type { ConflictStrategy } from '@/api/importWizard'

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
])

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
  return d.toLocaleTimeString(language, { hour: '2-digit', minute: '2-digit', second: '2-digit' })
}

export function importCategoryLabel(cat: string, t: TFunction): string {
  const safeCategory = safeBackendIdentifier(cat)
  return IMPORT_CATEGORY_KEYS.has(safeCategory)
    ? t(`importsPage.categories.${safeCategory}`)
    : t('importsPage.categories.unknown')
}

export function importJobErrorLabel(message: string, t: TFunction): string {
  if (message === 'privacy_zones: privacy zones not recognized') {
    return t('importsPage.diagnostics.context', {
      contextLabel: importCategoryLabel('privacy_zones', t),
      reason: t('importsPage.diagnostics.privacyZonesUnreadable'),
    })
  }
  return message
}

export function importFoundLabel(count: number, t: TFunction): string {
  return t('importsPage.found', { count })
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
  return t('importsPage.currentModule', {
    module: importCategoryLabel(module, t),
  })
}

export function importConflictStrategyOptions(
  t: TFunction,
): Array<{ value: ConflictStrategy; label: string; desc: string }> {
  return [
    {
      value: 'enrich_missing',
      label: t('importsPage.conflict.enrichMissing.label'),
      desc: t('importsPage.conflict.enrichMissing.desc'),
    },
    {
      value: 'replace_all',
      label: t('importsPage.conflict.replaceAll.label'),
      desc: t('importsPage.conflict.replaceAll.desc'),
    },
    {
      value: 'skip',
      label: t('importsPage.conflict.skip.label'),
      desc: t('importsPage.conflict.skip.desc'),
    },
  ]
}
