import { apiClient } from './client'

/** A variable that holds a key. ENCRYPTION_KEY_PREVIOUS holds several, counted from 1. */
interface KeyVariable {
  name: string
  position?: number
}

export interface KeyUsage {
  variables: KeyVariable[]
  /** New values are stored with this key. */
  current: boolean
  /** Stored values that need this key. */
  values: number
}

type CredentialStore =
  'server_settings' | 'map_layers' | 'user_map_layers' | 'llm_system_config' | 'komoot_credentials' | 'email_outbox'

/** Stored values that cannot be used with the configured keys, by reason. */
export interface UnusableStore {
  store: CredentialStore
  no_key: number
  misplaced: number
  no_address: number
}

export interface EncryptionUsage {
  can_store: boolean
  keys: KeyUsage[]
  /** Readable values that the server has not converted to the current key yet. */
  outdated: number
  /** The server converts nothing more until its next start. */
  settled: boolean
  /** The last run did not convert everything. Unless settled, the server tries again after ten minutes. */
  failing: boolean
  unusable: UnusableStore[]
}

export function fetchEncryptionUsage(): Promise<EncryptionUsage> {
  return apiClient<EncryptionUsage>('/admin/encryption')
}
