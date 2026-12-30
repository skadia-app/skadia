import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'
import type { TaskDefinition, TaskOwner } from '@/api/tasks'
import { getDisabledReason, type RunMessage } from '@/lib/taskLabels'

export const thClass =
  'px-3 py-2 text-left text-xs font-medium uppercase tracking-wide text-neutral-500 dark:text-neutral-400 whitespace-nowrap'
export const tdClass = 'px-3 py-2 align-top text-sm text-neutral-800 dark:text-neutral-200'
export const buttonClass =
  'px-2.5 py-1 rounded-md text-xs font-medium border border-neutral-300 dark:border-neutral-700 text-neutral-700 dark:text-neutral-200 hover:bg-neutral-100 dark:hover:bg-neutral-800 cursor-pointer disabled:opacity-50 disabled:cursor-not-allowed whitespace-nowrap'
/** Note for a task the server configuration switches off, with the raw setting as detail. */
export function DisabledByConfigNote({ task }: { task: TaskDefinition }) {
  const { text, detail } = getDisabledReason(task)
  return (
    <div className="text-xs font-normal text-amber-700 dark:text-amber-400">
      {text}
      {detail && (
        <>
          {' '}
          <code className="break-all font-mono">{detail}</code>
        </>
      )}
    </div>
  )
}

/** Failure of a run in its localized text, with the untranslated technical detail as code. */
export function FailureNote({ failure }: { failure: RunMessage }) {
  return (
    <div className="mt-0.5 text-xs text-red-700 dark:text-red-400">
      {failure.text}
      {failure.detail && (
        <div>
          <code className="break-all font-mono text-neutral-500 dark:text-neutral-500">{failure.detail}</code>
        </div>
      )}
    </div>
  )
}

/** Name an owner goes by: the display name, else the username; `fallback` without an owner. */
export function ownerLabel(owner: TaskOwner | null | undefined, fallback: string): string {
  return owner?.display_name?.trim() || owner?.username || fallback
}

/** Owner of a user's schedule or run, with the username below a differing display name. */
export function OwnerName({ owner }: { owner: TaskOwner | null | undefined }) {
  const { t } = useTranslation()
  const label = ownerLabel(owner, t('tasks.empty'))
  return (
    <>
      <div>{label}</div>
      {owner && label !== owner.username && (
        <div className="text-xs text-neutral-500 dark:text-neutral-400">{owner.username}</div>
      )}
    </>
  )
}

export function TableFrame({ children }: { children: ReactNode }) {
  return (
    <div className="overflow-x-auto rounded-lg border border-neutral-200 dark:border-neutral-800">
      <table className="min-w-full">{children}</table>
    </div>
  )
}
