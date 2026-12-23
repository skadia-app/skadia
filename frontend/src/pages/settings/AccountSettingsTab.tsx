import ApiKeysSection from './ApiKeysSection'
import type { MultipartManifest, MultipartManifestPart } from './account/backupImport'
import DangerZoneSection from './account/DangerZoneSection'
import DataImportSection from './account/DataImportSection'
import EmailSection from './account/EmailSection'
import PasswordSection from './account/PasswordSection'
import PreferencesSection from './account/PreferencesSection'
import ProfileSection from './account/ProfileSection'
import SessionsSection from './account/SessionsSection'

export { formatDataImportFailure, formatDataImportProgressMessage, parseImportResult } from './account/backupImport'

// The multipart archive owns its backup-format part names.
function isValidMultipartPartName(name: string): boolean {
  return name === 'metadata.zip' || /^files-\d{4}\.zip$/.test(name)
}

function multipartExpectedParts(manifest: MultipartManifest): MultipartManifestPart[] {
  const parts = Array.isArray(manifest.parts) ? manifest.parts.filter(part => isValidMultipartPartName(part.name)) : []
  if (!parts.some(part => part.name === 'metadata.zip')) {
    return [{ name: 'metadata.zip', role: 'metadata' }, ...parts]
  }
  return parts
}

export default function AccountSettingsTab() {
  return (
    <div className="space-y-6">
      <ProfileSection />
      <PreferencesSection />
      <EmailSection />
      <PasswordSection />
      <SessionsSection />
      <ApiKeysSection />
      <DataImportSection resolveMultipartParts={multipartExpectedParts} />
      <DangerZoneSection />
    </div>
  )
}
