// Small status pill used by the service and elevation panels.

export type CapBadgeStatus = 'active' | 'inactive' | 'loading' | 'warning'

export function CapBadge({ status, label }: { status: CapBadgeStatus; label: string }) {
  const containerClass =
    status === 'active'
      ? 'bg-emerald-100 text-emerald-700 dark:bg-emerald-900/30 dark:text-emerald-400'
      : status === 'warning'
        ? 'bg-amber-100 text-amber-700 dark:bg-amber-900/30 dark:text-amber-400'
        : 'bg-neutral-100 text-neutral-500 dark:bg-neutral-800 dark:text-neutral-400'
  const dotClass = status === 'active' ? 'bg-emerald-500' : status === 'warning' ? 'bg-amber-500' : 'bg-neutral-400'
  return (
    <span className={`inline-flex items-center gap-1.5 px-2 py-0.5 rounded-full text-xs font-medium ${containerClass}`}>
      <span
        className={`h-1.5 w-1.5 rounded-full flex-shrink-0 ${dotClass}${status === 'loading' ? ' animate-pulse' : ''}`}
      />
      {label}
    </span>
  )
}
