import { createContext, useContext, useState, type ReactNode } from 'react'
import { presetToRange, type DateRange } from '@/lib/accountDay'
import { useAccountToday } from '@/providers/UserProvider'

interface HealthRangeContextValue {
  from: string
  to: string
  setRange: (r: DateRange) => void
}

const HealthRangeContext = createContext<HealthRangeContextValue | null>(null)

export function HealthRangeProvider({ children }: { children: ReactNode }) {
  const today = useAccountToday()
  // The default follows the day. A chosen range stays as chosen.
  const [chosen, setRange] = useState<DateRange | null>(null)
  const range = chosen ?? presetToRange('30d', today)

  return (
    <HealthRangeContext.Provider value={{ from: range.from, to: range.to, setRange }}>
      {children}
    </HealthRangeContext.Provider>
  )
}

export function useHealthRange(): HealthRangeContextValue {
  const ctx = useContext(HealthRangeContext)
  if (!ctx) throw new Error('useHealthRange must be used within HealthRangeProvider')
  return ctx
}
