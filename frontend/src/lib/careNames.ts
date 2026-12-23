import type { TFunction } from 'i18next'
import type {
  WorkshopOperation,
  WorkshopRow,
  WorkshopView,
  Notice,
  NoticePage,
  ServicePayload,
} from '@/api/workshopTypes'
import { type LocalizedString, localizeString, supportedLanguageFrom } from '@/i18n/localizedString'
import { getActiveSchema } from './gearSchema'
import { displayServiceIntervalName } from './i18nDisplay'

interface CareName {
  id?: string
  /** The default the task or measurement series was created from. */
  key?: string
  name?: string
}

let labelsByKey: Map<string, LocalizedString[]> | undefined

/** The names the built-in catalog gives its tasks and measurements; one key can carry several across types. */
function defaultLabels(key: string) {
  if (!labelsByKey) {
    labelsByKey = new Map()
    const schema = getActiveSchema()
    const templates = schema.templates ?? []
    for (const source of [
      ...(schema.componentTypes ?? []).map(type => type.workshop),
      ...templates,
      ...templates.flatMap(template => template.slots),
    ] as ({ tasks?: Default[]; measurements?: Default[] } | undefined)[])
      for (const item of [...(source?.tasks ?? []), ...(source?.measurements ?? [])])
        labelsByKey.set(item.key, [...(labelsByKey.get(item.key) ?? []), item.labels])
  }
  return labelsByKey.get(key) ?? []
}

/** The name the catalog gives work or measurements of a key, unless its types name them differently. */
export function defaultCareName(key: string, language: string) {
  const [name, ...others] = new Set(
    defaultLabels(key).map(labels => localizeString(labels, supportedLanguageFrom(language))),
  )
  return others.length ? undefined : name
}

interface Default {
  key: string
  labels: LocalizedString
}

/**
 * The name of a task or measurement series in the display language. Records keep the name in the language they were
 * created in: a name the catalog gave follows the language, a name of the user's own stays as written.
 */
export function careName({ id, key, name = '' }: CareName, t: TFunction, language: string) {
  const labels = key && defaultLabels(key).find(item => Object.values(item).includes(name))
  if (labels) return localizeString(labels, supportedLanguageFrom(language))
  return id?.startsWith('legacy:') ? displayServiceIntervalName(name, t) : name
}

/** Puts the names of all tasks, measurement series and reminders of a view into the display language. */
export function localizeCareNames(view: WorkshopView, t: TFunction, language: string): WorkshopView {
  const named = <T extends CareName>(item: T): T => {
    const name = careName(item, t, language)
    return name === (item.name ?? '') ? item : { ...item, name }
  }
  const page = (notices: NoticePage): NoticePage => ({
    ...notices,
    first: notices.first && named<Notice>(notices.first),
    rows: notices.rows?.map(named) ?? null,
  })
  const row = (item: WorkshopRow): WorkshopRow => ({
    ...item,
    ...(item.notices && { notices: page(item.notices) }),
    ...(item.care && {
      care: {
        ...item.care,
        definitions: item.care.definitions?.map(named) ?? null,
        series: item.care.series?.map(named) ?? null,
      },
    }),
  })
  const operation = (item: WorkshopOperation): WorkshopOperation => {
    const service = item.data?.service as ServicePayload | undefined
    if (!service?.task && !service?.series) return item
    return {
      ...item,
      data: {
        ...item.data,
        service: {
          ...service,
          ...(service.task && { task: named(service.task) }),
          ...(service.series && { series: named(service.series) }),
        },
      },
    }
  }
  return {
    ...view,
    ...(view.gear && { gear: row(view.gear) }),
    ...(view.part && { part: row(view.part) }),
    ...(view.items && { items: view.items.map(row) }),
    ...(view.notices && { notices: page(view.notices) }),
    ...(view.operations && { operations: view.operations.map(operation) }),
    ...(view.audit && { audit: view.audit.map(operation) }),
    ...(view.measurementSeries && {
      measurementSeries: Object.fromEntries(
        Object.entries(view.measurementSeries).map(([id, series]) => [id, named(series)]),
      ),
    }),
  }
}
