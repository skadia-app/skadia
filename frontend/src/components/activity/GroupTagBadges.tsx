import { useTranslation } from 'react-i18next'
import { Link } from 'react-router-dom'

import type { Tag } from '@/api/tags'
import type { GroupTag } from '@/api/types'
import { displayTagName } from '@/lib/i18nDisplay'
import { getTagBadgeStyle } from '@/lib/tagUtils'

interface GroupTagBadgesProps {
  groupTags: readonly GroupTag[] | undefined
  allTags: readonly Tag[] | undefined
  /** Each tag leads to the recording that has it. Leave it out where a click would discard input. */
  linked?: boolean
}

/**
 * The tags of the other recordings of an activity: dashed, to tell them from its
 * own, and without a remove button, since they can only be removed there. The
 * parent lays them out next to its own tags.
 */
export default function GroupTagBadges({ groupTags = [], allTags, linked = false }: GroupTagBadgesProps) {
  const { t } = useTranslation()
  return groupTags.map(groupTag => {
    const tag = allTags?.find(candidate => candidate.id === groupTag.tag_id)
    const name = tag ? displayTagName(tag, t) : groupTag.name
    const origin = t(groupTag.source === 'part' ? 'tagsBadges.fromPart' : 'tagsBadges.fromRecording', { tag: name })
    const className =
      'inline-flex items-center gap-1.5 rounded-full border border-dashed border-neutral-400 px-2.5 py-1 text-xs font-medium text-neutral-700 dark:border-neutral-500 dark:text-neutral-300'
    // The border stays neutral: in a very light or dark color it would disappear.
    const dot = tag?.color && (
      <span aria-hidden="true" className="h-2 w-2 shrink-0 rounded-full" style={getTagBadgeStyle(tag.color)} />
    )
    return linked ? (
      <Link
        key={groupTag.tag_id}
        to={`/activities/${groupTag.activity_id}`}
        title={origin}
        aria-label={origin}
        className={`${className} transition-colors hover:bg-neutral-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-DEFAULT dark:hover:bg-neutral-800`}
      >
        {dot}
        {name}
      </Link>
    ) : (
      <span key={groupTag.tag_id} title={origin} className={className}>
        {dot}
        <span aria-hidden="true">{name}</span>
        <span className="sr-only">{origin}</span>
      </span>
    )
  })
}
