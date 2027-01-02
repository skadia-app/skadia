import { useTranslation } from 'react-i18next'
import type { AgentOperation } from '@/api/agentOperations'
import {
  type ConfirmSubject,
  type ConfirmText,
  formatConfirmSummary,
  useConfirmText,
} from '@/components/chat/confirmFormat'

interface ChangeText extends Omit<ConfirmText, 'summary'> {
  /** What is to change. */
  title: string
  /** How far it reaches, if the summary says so. */
  reach: string
}

const subject = ({ tool, summary, summary_params, preview }: AgentOperation): ConfirmSubject => ({
  tool,
  // The text of the server is one line, whatever the names in it contain.
  summary: summary.replace(/\s+/g, ' '),
  summaryParams: summary_params ?? undefined,
  preview,
})

/** A longer summary names the change in its first line. The chat shows it as one text. */
function splitSummary(summary: string): Pick<ChangeText, 'title' | 'reach'> {
  const [title = '', ...rest] = summary.split('\n')
  return { title, reach: rest.join('\n') }
}

/** Summary and preview of a change in the words of the confirmation in the chat. */
export function useChangeText(operation: AgentOperation): ChangeText {
  const { summary, previewText, rulePreview } = useConfirmText(subject(operation))
  return { ...splitSummary(summary), previewText, rulePreview }
}

/** Names changes that are not on the page, such as the one a decision returned. */
export function useChangeTitle(): (operation: AgentOperation) => string {
  const { t, i18n } = useTranslation()
  return operation => splitSummary(formatConfirmSummary(subject(operation), t, i18n)).title
}
