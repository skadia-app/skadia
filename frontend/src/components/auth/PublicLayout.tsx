import { Outlet } from 'react-router-dom'
import PublicLanguageSelector from '@/components/auth/PublicLanguageSelector'

/** Layout route for pages reachable without a session; adds the language picker. */
export default function PublicLayout() {
  return (
    <div className="relative">
      <PublicLanguageSelector className="absolute right-4 top-4 z-10" />
      <Outlet />
    </div>
  )
}
