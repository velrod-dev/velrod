import { EllipsisIcon } from 'lucide-react'
import { useRef, type ReactNode, type RefObject } from 'react'
import type { ConfirmDialogHandle } from '@/components/confirm-dialog'
import { Button } from '@/components/ui/button'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'

// One of a row's actions, which opens the dialog dialogRef holds, or runs at once, unless it's unavailable, with why
export type RowMenuItem = { label: ReactNode; destructive?: boolean; unavailable?: string } & ({ dialogRef: RefObject<ConfirmDialogHandle | null> } | { run: () => void })

/** A table row's actions: a button that opens a menu, whose items each do theirs once the menu has closed. */
export function RowMenu({
  name,
  items,
}: {
  // What the row is, which names the button
  name: string
  items: RowMenuItem[]
}) {
  const triggerRef = useRef<HTMLButtonElement>(null)
  const chosen = useRef<RowMenuItem>(undefined)

  return (
    <DropdownMenu
      onOpenChangeComplete={(open) => {
        const item = chosen.current
        if (open || !item) return
        chosen.current = undefined
        // A menu closed by a pointer leaves focus nowhere, so the dialog would have nothing to return it to
        triggerRef.current?.focus()
        if ('run' in item) item.run()
        else item.dialogRef.current?.open()
      }}
    >
      <DropdownMenuTrigger ref={triggerRef} render={<Button variant="ghost" size="icon-sm" />}>
        <EllipsisIcon aria-hidden="true" />
        <span className="sr-only">Actions for {name}</span>
      </DropdownMenuTrigger>
      {/* As wide as its items, rather than its small trigger */}
      <DropdownMenuContent align="end" className="w-max">
        {items.map((item, i) => (
          <DropdownMenuItem
            key={i}
            variant={item.destructive ? 'destructive' : 'default'}
            unavailable={item.unavailable}
            onClick={() => (chosen.current = item)}
          >
            {item.label}
          </DropdownMenuItem>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
