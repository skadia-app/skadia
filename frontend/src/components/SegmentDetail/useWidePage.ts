import { useMediaQuery } from '@/hooks/useMediaQuery'

/** Whether the segment page has room for map and chart side by side, for tables and for all filters in a row. */
export const useWidePage = () => useMediaQuery('(min-width: 64rem)', true)
