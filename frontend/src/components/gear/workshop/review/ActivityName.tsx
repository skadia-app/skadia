import { inlineLinkClass } from '../controls'

export function ActivityName({
  id,
  title,
  onActivity,
}: {
  id: string
  title: string
  onActivity?: (id: string) => void
}) {
  return onActivity ? (
    <button
      className={`wrap-anywhere text-start font-semibold ${inlineLinkClass}`}
      type="button"
      onClick={() => onActivity(id)}
    >
      {title}
    </button>
  ) : (
    <strong className="wrap-anywhere">{title}</strong>
  )
}
