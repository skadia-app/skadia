import { useMediaQuery } from '@/hooks/useMediaQuery'

/** Whether the page shows on a phone-sized screen, where lists come first and filters move into a sheet. */
export function useCompactScreen() {
  return !useMediaQuery('(min-width: 40rem)', true)
}
