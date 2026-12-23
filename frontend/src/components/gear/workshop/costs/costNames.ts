import { createContext, useContext } from 'react'
import { useTranslation } from 'react-i18next'

/**
 * Names of equipment and parts by ID. Cost rows cover only the selected view, while a
 * posting or a former position can refer to anything the account has.
 */
export const CostNames = createContext<ReadonlyMap<string, string>>(new Map())

/** Labels equipment and parts outside the cost rows by name, or neutrally while the name is unknown. */
export function useCostName() {
  const { t } = useTranslation()
  const names = useContext(CostNames)
  return (kind: 'gear' | 'part', id: string) =>
    names.get(id) || t(`workshop.costs.fields.${kind === 'gear' ? 'unknownGear' : 'unknownPart'}`)
}
