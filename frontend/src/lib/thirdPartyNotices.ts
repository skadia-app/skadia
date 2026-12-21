import { publicSource } from './publicSource'

import type { NoticeComponent } from './noticeComponent'

interface Notices {
  schemaVersion: number
  components: NoticeComponent[]
  texts: Record<string, string>
}

function nonempty(value: unknown): value is string {
  return typeof value === 'string' && value.trim().length > 0
}

function componentName(component: NoticeComponent) {
  return component.version ? `${component.name} ${component.version}` : component.name
}

function validateComponent(component: NoticeComponent, texts: Notices['texts']) {
  if (
    !nonempty(component.id) ||
    !nonempty(component.name) ||
    !(component.version === null || nonempty(component.version)) ||
    !nonempty(component.license) ||
    !['package', 'embedded', 'font', 'icon', 'data'].includes(component.kind) ||
    !Array.isArray(component.carriers) ||
    !component.carriers.every(nonempty) ||
    !Array.isArray(component.texts) ||
    !component.texts.length ||
    !component.texts.every(
      ref =>
        nonempty(ref.label) &&
        nonempty(ref.role) &&
        nonempty(ref.hash) &&
        Object.hasOwn(texts, ref.hash) &&
        nonempty(texts[ref.hash]),
    )
  )
    throw new Error('Invalid component notice')
}

export async function fetchNotices(url: string, signal: AbortSignal) {
  const response = await fetch(url, { signal, mode: 'same-origin', credentials: 'omit', redirect: 'error' })
  if (!response.ok || response.headers.get('content-type')?.split(';')[0].trim() !== 'application/json') {
    throw new Error('Expected JSON notices')
  }
  const data: Notices = await response.json()
  if (
    data.schemaVersion !== 1 ||
    !Array.isArray(data.components) ||
    !data.components.length ||
    !data.texts ||
    typeof data.texts !== 'object' ||
    Array.isArray(data.texts)
  )
    throw new Error('Invalid notices')

  const names = new Map<string, string>()
  for (const component of data.components) {
    validateComponent(component, data.texts)
    if (names.has(component.id)) throw new Error('Duplicate component')
    names.set(component.id, componentName(component))
  }
  return data.components.map(component => ({
    ...component,
    source: publicSource(component.source),
    carriers: component.carriers.map(id => {
      const name = names.get(id)
      if (!name) throw new Error('Unknown carrier')
      return name
    }),
    texts: component.texts.map(ref => ({ ...ref, text: data.texts[ref.hash] })),
  }))
}

export type ComponentNotice = Awaited<ReturnType<typeof fetchNotices>>[number]
