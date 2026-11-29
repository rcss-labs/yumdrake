import { plural } from './runModel'

/** The words of the restore confirmation, shared by the run page and the service page. */
export function restoreDialogCopy(services: string[]): { title: string; body: string; confirmLabel: string } {
  return {
    title: `Restore ${plural(services.length, 'service')}?`,
    body: `This restores ${services.join(', ')} to what they ran before and starts the restore now. Nothing waits for a second click.`,
    confirmLabel: 'Restore now',
  }
}
