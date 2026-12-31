import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { ClosureOnRoute } from '@/hooks/routePlanner/routeClosures'
import { noticeText } from '@/lib/noticeText'

export function useClosureTitle() {
  const { t, i18n } = useTranslation()
  return ({ closure }: ClosureOnRoute) =>
    noticeText(closure.names, i18n.language) ?? { text: t('map.closures.kinds.closure'), foreign: null }
}

/**
 * What the warning keeps while one route is planned. The strip itself moves to
 * another place of the page when the side panel of a phone opens or closes.
 */
export function useClosureStrip(closures: ClosureOnRoute[], editSession: symbol) {
  const { t } = useTranslation()
  const title = useClosureTitle()
  const [allFor, setAllFor] = useState<symbol | null>(null)
  const known = useRef<{ editSession: symbol; ids: Set<number> }>({ editSession, ids: new Set() })
  const [announcement, setAnnouncement] = useState('')
  useEffect(() => {
    if (known.current.editSession !== editSession) known.current = { editSession, ids: new Set() }
    const added = closures.filter(({ closure }) => !known.current.ids.has(closure.id))
    known.current.ids = new Set(closures.map(({ closure }) => closure.id))
    if (closures.length === 0) setAnnouncement('')
    if (added.length > 0) {
      const names = added.map(found => title(found).text).join(', ')
      setAnnouncement(t('map.routeClosures.found', { count: added.length, names }))
    }
  }, [closures, editSession])
  const showsAll = allFor === editSession
  return {
    /** For screen readers: the closures that were not there before. */
    announcement,
    showsAll,
    toggleAll: () => setAllFor(showsAll ? null : editSession),
  }
}
