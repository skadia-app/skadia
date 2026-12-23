import { useSyncExternalStore } from 'react'
import { authSession } from '@/lib/authSession'
import type { EffectiveGearSchema, PersonalCatalog } from '@/lib/gearSchema'
import type { Choices } from './capture'
import type { Selection } from './model'

/** One open change of the personal catalog. */
export interface EditSession {
  revision: string
  etag: string | null
  snapshot: EffectiveGearSchema
  draft: PersonalCatalog
  selected: Selection
  promoted?: { type: string; name: string }
  imported?: string[]
  /** Something would be lost if the draft were dropped. */
  touched?: boolean
  /** Fields whose defaults the draft gave up together with the field. */
  dropped?: string[]
}

/** The equipment or part a template is being built from, with the details chosen so far. */
export interface CaptureDraft {
  selected: string
  choices: Choices
}

interface Drafts {
  edit?: EditSession
  capture?: CaptureDraft
}

// Tabs of the equipment page unmount their content, so an unsaved draft lives here until it is saved, discarded or the
// session of the account ends.
let kept: { session: number; drafts: Drafts } = { session: -1, drafts: {} }
const subscribers = new Set<() => void>()

function warn(event: BeforeUnloadEvent) {
  event.preventDefault()
}

function keep(change: Drafts) {
  const session = authSession.revision
  kept = { session, drafts: { ...(kept.session === session ? kept.drafts : {}), ...change } }
  if (kept.drafts.edit?.touched) window.addEventListener('beforeunload', warn)
  else window.removeEventListener('beforeunload', warn)
  for (const notify of subscribers) notify()
}

function subscribe(notify: () => void) {
  subscribers.add(notify)
  return () => subscribers.delete(notify)
}

const none: Drafts = {}
const current = () => (kept.session === authSession.revision ? kept.drafts : none)

export const setEdit = (edit?: EditSession) => keep({ edit })
export const setCapture = (capture?: CaptureDraft) => keep({ capture })
export const startCapture = () => setCapture({ selected: '', choices: {} })

/** State of the catalog page that survives leaving and returning to it. */
export function useCatalogDrafts(): Drafts {
  return useSyncExternalStore(subscribe, current)
}
