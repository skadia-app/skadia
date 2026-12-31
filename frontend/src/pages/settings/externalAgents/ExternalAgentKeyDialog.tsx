import { useId } from 'react'
import { useTranslation } from 'react-i18next'
import { CopyButton } from '@/components/apiKeys/CopyButton'
import { KeyRevealDialog } from '@/components/apiKeys/KeyRevealDialog'
import { EXTERNAL_AGENTS_KEY as KEY, mcpAddress, mcpConfiguration } from './externalAgents'

interface ExternalAgentKeyDialogProps {
  title: string
  secret: string
  onClose: () => void
}

/** Shows the new key once, with everything an agent program needs to connect. */
export function ExternalAgentKeyDialog({ title, secret, onClose }: ExternalAgentKeyDialogProps) {
  const { t } = useTranslation()
  const id = useId()
  const address = mcpAddress()
  const configuration = mcpConfiguration(address, secret)
  const copyFailed = t(`${KEY}.connect.copyFailed`)

  const parts = [
    { name: 'address', text: address },
    { name: 'configuration', text: configuration },
  ] as const

  return (
    <KeyRevealDialog
      title={title}
      secret={secret}
      copyFailedMessage={copyFailed}
      className="w-[calc(100%-2rem)] max-h-[calc(100dvh-2rem)] overflow-y-auto p-4 wrap-anywhere sm:p-6"
      onClose={onClose}
    >
      {parts.map(({ name, text }) => (
        <div key={name} className="space-y-1.5">
          <div className="flex items-end justify-between gap-3">
            <div className="min-w-0">
              <h3 id={`${id}-${name}`} className="text-sm font-medium">
                {t(`${KEY}.connect.${name}`)}
              </h3>
              <p className="mt-0.5 text-xs text-neutral-500 dark:text-neutral-400">{t(`${KEY}.connect.${name}Hint`)}</p>
            </div>
            <CopyButton
              text={text}
              copiedLabel={t(`${KEY}.connect.copied`)}
              failedMessage={copyFailed}
              describedBy={`${id}-${name}`}
            />
          </div>
          <pre className="select-all whitespace-pre-wrap break-all rounded-lg border border-neutral-200 bg-neutral-50 p-3 font-mono text-xs text-neutral-800 dark:border-neutral-700 dark:bg-neutral-800/50 dark:text-neutral-200">
            {text}
          </pre>
        </div>
      ))}
      <p className="text-sm text-neutral-600 dark:text-neutral-400">{t(`${KEY}.dataNotice`)}</p>
    </KeyRevealDialog>
  )
}
