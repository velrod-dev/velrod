import type { Action } from '@/components/service-actions'
import { DropdownMenuItem, DropdownMenuSeparator } from '@/components/ui/dropdown-menu'

/** A menu's groups of actions, between separators. */
export function ActionItems({ groups }: { groups: Action[][] }) {
  return groups
    .filter((g) => g.length > 0)
    .flatMap((group, i) => [
      ...(i > 0 ? [<DropdownMenuSeparator key={`separator-${i}`} />] : []),
      ...group.map(({ label, icon: Icon, run, destructive, unavailable }) => (
        <DropdownMenuItem key={label} variant={destructive ? 'destructive' : 'default'} unavailable={unavailable} onClick={run}>
          <Icon aria-hidden="true" />
          {label}
        </DropdownMenuItem>
      )),
    ])
}
