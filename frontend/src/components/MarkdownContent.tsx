import type { ComponentPropsWithoutRef } from 'react'
import ReactMarkdown, { type Components, type ExtraProps } from 'react-markdown'
import remarkGfm from 'remark-gfm'
import { ImageIcon } from 'lucide-react'
import { imageLinkHref, isAutoLoadableImageSrc } from '@/lib/markdownImages'

/**
 * Image in rendered Markdown. Sources from Skadia itself load as usual; any
 * other image is shown as a link with its description and address, so it is
 * only fetched when the user opens it.
 */
function MarkdownImage({ src, alt, title }: ComponentPropsWithoutRef<'img'> & ExtraProps) {
  const source = typeof src === 'string' ? src : ''
  if (source !== '' && isAutoLoadableImageSrc(source)) {
    return <img src={source} alt={alt ?? ''} title={title} loading="lazy" />
  }
  const href = source === '' ? null : imageLinkHref(source)
  if (!href) return alt ? <span>{alt}</span> : null
  return (
    <a
      href={href}
      target="_blank"
      rel="noopener noreferrer nofollow"
      title={title}
      className="inline-flex items-baseline gap-1 break-all"
      data-markdown-image-link=""
    >
      <ImageIcon className="h-3.5 w-3.5 shrink-0 self-center" aria-hidden="true" />
      <span>
        {alt ? `${alt} ` : ''}({href})
      </span>
    </a>
  )
}

const MARKDOWN_COMPONENTS: Components = { img: MarkdownImage }
const REMARK_PLUGINS = [remarkGfm]

/**
 * Renders Markdown text (GitHub flavour). Use this for every Markdown shown in
 * the UI instead of react-markdown directly: it keeps images from foreign
 * servers from loading without a click.
 */
export default function MarkdownContent({ children }: { children: string }) {
  return (
    <ReactMarkdown remarkPlugins={REMARK_PLUGINS} components={MARKDOWN_COMPONENTS}>
      {children}
    </ReactMarkdown>
  )
}
