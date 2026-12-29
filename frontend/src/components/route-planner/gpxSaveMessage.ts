/** The panel and both save dialogs explain the same blocked operation. */
export function gpxSaveMessage(reason: string | null) {
  switch (reason) {
    case 'line':
      return 'routePlanner.originalProtection.saveBlockedLine'
    case 'points':
    case 'distanceM':
      return 'routePlanner.originalProtection.saveBlockedLimit'
    case 'profile':
    case 'original':
      return 'routePlanner.originalProtection.saveBlockedProfile'
    case 'name':
      return 'gpx.save.name'
    case 'sport':
      return 'gpx.save.sport'
    default:
      return null
  }
}
