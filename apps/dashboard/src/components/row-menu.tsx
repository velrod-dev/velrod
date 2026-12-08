import { EllipsisIcon } from 'lucide-react'
import { useRef, type ReactNode, type RefObject } from 'react'
import type { ConfirmDialogHandle } from '@/components/confirm-dialog'
import { Button } from '@/components/ui/button'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'

/**
 * A table row's actions: a button that opens a menu, whose one destructive item opens the dialog dialogRef holds once
 * the menu has closed.
 */
export function RowMenu({
  name,
  item,
  dialogRef,
}: {
  // What the row is, which names the button
  name: string
  item: ReactNode
  dialogRef: RefObject<ConfirmDialogHandle | null>
}) {
  const triggerRef = useRef<HTMLButtonElement>(null)
  const chosen = useRef(false)

  return (
    <DropdownMenu
      onOpenChangeComplete={(open) => {
        if (open || !chosen.current) return
        chosen.current = false
        // A menu closed by a pointer leaves focus nowhere, so the dialog would have nothing to return it to
        triggerRef.current?.focus()
        dialogRef.current?.open()
      }}
    >
      <DropdownMenuTrigger ref={triggerRef} render={<Button variant="ghost" size="icon-sm" />}>
        <EllipsisIcon aria-hidden="true" />
        <span className="sr-only">Actions for {name}</span>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        <DropdownMenuItem variant="destructive" onClick={() => (chosen.current = true)}>
          {item}
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
