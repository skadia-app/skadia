import { useAccountCurrency } from '@/providers/UserProvider'

/** The one order of currencies side by side: the currency of the account first, the others by their code. */
export function useCurrencyOrder() {
  const own = useAccountCurrency()
  return (a: string, b: string) => Number(b === own) - Number(a === own) || a.localeCompare(b)
}
