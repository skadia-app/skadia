import type { TFunction } from 'i18next'

const PLATFORM_NAMES: Record<string, string> = {
  garmin: 'Garmin',
  komoot: 'Komoot',
  strava: 'Strava',
}

const FILE_FORMATS = new Set(['fit', 'gpx', 'tcx'])

/** Name of the platform or file a value was imported from; unknown codes are not shown. */
export function importSourceLabel(source: string | null | undefined, t: TFunction): string {
  const code = source ?? ''
  if (code === 'agent') return t('importsPage.hub.platforms.agent')
  if (Object.hasOwn(PLATFORM_NAMES, code)) return PLATFORM_NAMES[code]
  return t(`activityOperations.sportConflict.sources.${FILE_FORMATS.has(code) ? code : 'unknown'}`)
}
