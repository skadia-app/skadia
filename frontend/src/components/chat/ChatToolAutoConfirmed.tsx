import { useId, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { ChevronDown, ChevronRight, Zap } from 'lucide-react'
import { useConfirmText } from './confirmFormat'
import RuleConfirmationPreview from './RuleConfirmationPreview'
import type { ToolConfirmRequest } from './ChatToolConfirm'

interface ChatToolAutoConfirmedProps {
  request: ToolConfirmRequest
}

// Reports a write that ran without a click: what was done and under which
// setting. The preview of the replaced confirmation stays available.
export default function ChatToolAutoConfirmed({ request }: ChatToolAutoConfirmedProps) {
  const { t } = useTranslation()
  const [expanded, setExpanded] = useState(false)
  const previewId = useId()
  const { summary, previewText, rulePreview } = useConfirmText(request)

  return (
    <div className="my-2 rounded-lg border border-neutral-200 bg-neutral-50 p-3 text-sm text-neutral-900 dark:border-neutral-700 dark:bg-neutral-900 dark:text-neutral-100">
      <div className="flex items-start gap-2">
        <Zap className="mt-0.5 h-4 w-4 shrink-0 text-neutral-500" aria-hidden="true" />
        <div className="min-w-0">
          <div className="font-medium">{summary}</div>
          <div className="mt-1 text-xs text-neutral-500 dark:text-neutral-400">
            {t('chatPage.confirm.autoConfirmed.label')}
            {request.source && (
              <>
                {' · '}
                {t(`chatPage.confirm.autoConfirmed.sources.${request.source}`)}
              </>
            )}
          </div>
          <div className="mt-1 font-mono text-[11px] text-neutral-500">{request.tool}</div>
        </div>
      </div>
      {(previewText || rulePreview) && (
        <div className="mt-2">
          <button
            type="button"
            aria-expanded={expanded}
            aria-controls={previewId}
            onClick={() => setExpanded(open => !open)}
            className="inline-flex cursor-pointer items-center gap-1 text-xs font-medium text-neutral-600 hover:text-neutral-900 dark:text-neutral-400 dark:hover:text-neutral-100"
          >
            {expanded ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
            {expanded
              ? t('chatPage.confirm.autoConfirmed.hidePreview')
              : t('chatPage.confirm.autoConfirmed.showPreview')}
          </button>
          {expanded && rulePreview && (
            <div id={previewId}>
              <RuleConfirmationPreview preview={rulePreview} />
            </div>
          )}
          {expanded && previewText && (
            <pre
              id={previewId}
              className="mt-2 max-h-48 overflow-auto rounded-md border border-neutral-200 bg-white/80 p-2 text-[11px] leading-4 text-neutral-700 dark:border-neutral-700 dark:bg-neutral-950/60 dark:text-neutral-200"
            >
              {previewText}
            </pre>
          )}
        </div>
      )}
    </div>
  )
}
