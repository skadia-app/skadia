import { useTranslation } from 'react-i18next'
import { changedTileTemplateError } from '@/lib/tileTemplate'

interface TileTemplateHintProps {
  id: string
  address: string
  /** Address the layer already has. */
  storedAddress?: string | null
}

/** Explains below the address field of a layer form why the address cannot be saved. */
export default function TileTemplateHint({ id, address, storedAddress }: TileTemplateHintProps) {
  const { t } = useTranslation()
  const code = changedTileTemplateError(address, storedAddress)
  return (
    <p id={id} role="status" className="text-xs text-red-500 dark:text-red-400 break-words empty:hidden">
      {code && t(`mapLayers.addressErrors.${code}`)}
    </p>
  )
}
