import { Fragment } from 'react'
import { useTranslation } from 'react-i18next'
import type { NoticeCredit as Credit, NoticeParty } from '@/api/geoNotices'

function Out({ href, children }: { href: string; children: string }) {
  return (
    <a href={href} target="_blank" rel="noopener noreferrer" className="text-accent-DEFAULT hover:underline">
      {children}
    </a>
  )
}

/**
 * Author, titles and license of notices, and that they were edited, as the
 * licenses ask for. Without an offer of the author the source has them.
 */
export function NoticeCredit({
  credit: { author, datasets, license },
  source,
}: {
  credit: Credit
  source: Pick<NoticeParty, 'name' | 'url'>
}) {
  const { t } = useTranslation()
  const titles =
    datasets.length > 0
      ? datasets
      : [{ title: t('map.closures.title', { source: source.name }), url: source.url ?? license.uri }]
  return (
    <>
      {author.name}
      {titles.map(({ title, url }, i) => (
        <Fragment key={url}>
          {i === 0 ? ': ' : ', '}
          <Out href={url}>{title}</Out>
        </Fragment>
      ))}
      {' ('}
      <Out href={license.uri}>{license.name}</Out>
      {`), ${t('map.closures.edited')}`}
    </>
  )
}
