import { useEffect, useRef, useState } from 'react'
import type { WorkshopRow } from '@/api/workshop'
import { useDocumentImage } from './useDocumentImage'

export type ThumbnailSize = 'small' | 'large'

const sizes: Record<ThumbnailSize, string> = {
  small: 'size-8 shrink-0 rounded-md',
  large: 'size-full',
}

/**
 * The photo of a workshop row, loaded only once it scrolls into view. The row
 * names its photo document, so no further request is needed to find it.
 */
export function WorkshopThumbnail({
  documentId,
  alt,
  size = 'small',
}: {
  documentId: string
  alt: string
  size?: ThumbnailSize
}) {
  const frame = useRef<HTMLSpanElement>(null)
  const [visible, setVisible] = useState(() => typeof IntersectionObserver === 'undefined')
  const { src, onError } = useDocumentImage(documentId, size === 'small' ? 'thumb' : 'card', visible)

  useEffect(() => {
    const node = frame.current
    if (visible || !node) return
    const observer = new IntersectionObserver(
      entries => {
        if (entries.some(entry => entry.isIntersecting)) setVisible(true)
      },
      { rootMargin: '200px' },
    )
    observer.observe(node)
    return () => observer.disconnect()
  }, [visible])

  return (
    <span
      ref={frame}
      className={`block overflow-hidden bg-neutral-100 dark:bg-neutral-800 ${sizes[size]}`}
      data-testid="workshop-thumbnail"
    >
      {src && (
        <img src={src} alt={alt} loading="lazy" decoding="async" onError={onError} className="size-full object-cover" />
      )}
    </span>
  )
}

/** A thumbnail for rows with a photo; nothing for rows without one. */
export function workshopImage(row: WorkshopRow, size: ThumbnailSize = 'small') {
  return row.photoDocumentId ? (
    <WorkshopThumbnail key={row.photoDocumentId} documentId={row.photoDocumentId} alt={row.name} size={size} />
  ) : undefined
}
