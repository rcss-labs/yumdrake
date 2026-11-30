import { plural } from './runModel'

/** The words of the restore confirmation, shared by the run page and the service page. */
export function restoreDialogCopy(services: string[], approvalRequired = false, site = false): { title: string; body: string; confirmLabel: string } {
  const list = services.join(', ')
  const siteNote = site ? ' A published site is put back file by file; a file that changed since the run is left alone.' : ''
  return {
    title: `Restore ${plural(services.length, 'service')}?`,
    body: approvalRequired
      ? `This restores ${list} to what they ran before.${siteNote} It waits for approval before it starts.`
      : `This restores ${list} to what they ran before and starts the restore now.${siteNote} Nothing waits for a second click.`,
    confirmLabel: 'Restore now',
  }
}
