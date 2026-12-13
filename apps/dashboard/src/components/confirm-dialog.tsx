import { useId, useImperativeHandle, useRef, type ReactNode, type Ref } from 'react'
import { FormErrors } from '@/components/form-field'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'

// Opens the dialog from elsewhere, such as an item in a menu
export type ConfirmDialogHandle = { open: () => void }

// A modal's box, for every dialog that asks or tells something over the page. In the top layer it still inherits from
// where it sits, like a table cell's alignment and no wrapping.
export const modalClass =
  'm-auto max-h-[min(40rem,calc(100dvh-2rem))] w-[min(34rem,calc(100%-2rem))] flex-col rounded-xl bg-popover text-start text-sm whitespace-normal text-popover-foreground ring-1 ring-foreground/10 backdrop:bg-black/50 open:flex'

/**
 * A button that opens a modal asking to confirm what it starts. Cancel, the safe choice, takes focus; Esc, and clicking
 * outside where browsers support closedby, cancel too. onConfirm gets a function that closes the dialog, for once what
 * it starts has started. Without a label there's no button, and ref opens it.
 */
export function ConfirmDialog({
  ref,
  label,
  variant = 'outline',
  title,
  intro,
  children,
  confirm,
  pendingLabel = 'Starting…',
  destructive = false,
  pending,
  error,
  errorTitle,
  onOpen,
  onConfirm,
}: {
  ref?: Ref<ConfirmDialogHandle>
  // The button's content, which names what it starts
  label?: ReactNode
  variant?: 'default' | 'outline' | 'ghost'
  title: string
  intro: ReactNode
  children?: ReactNode
  confirm: string
  // The confirm button's text while what it starts is under way
  pendingLabel?: string
  destructive?: boolean
  pending: boolean
  error: string | undefined
  errorTitle: string
  onOpen?: () => void
  onConfirm: (close: () => void) => void
}) {
  const dialogRef = useRef<HTMLDialogElement>(null)
  const cancelRef = useRef<HTMLButtonElement>(null)
  const titleId = useId()

  const open = () => {
    onOpen?.()
    dialogRef.current?.showModal()
    // React's autoFocus doesn't write the attribute showModal() looks for; Cancel is the safe choice
    cancelRef.current?.focus()
  }
  useImperativeHandle(ref, () => ({ open }))

  return (
    <>
      {label ? (
        <Button type="button" size="sm" variant={variant} onClick={open}>
          {label}
        </Button>
      ) : null}
      <dialog
        ref={dialogRef}
        aria-labelledby={titleId}
        // Clicking outside closes it too, where browsers support closedby; Esc does everywhere
        {...({ closedby: 'any' } as object)}
        className={modalClass}
      >
        {/* With no body, the footer's border alone divides it */}
        <header className={cn('flex shrink-0 flex-col gap-1 px-5 py-4', children && 'border-b')}>
          <h1 id={titleId} className="text-base font-medium">
            {title}
          </h1>
          <p className="text-muted-foreground">{intro}</p>
        </header>
        {children ? <div className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto px-5 py-4">{children}</div> : null}
        <footer className="flex shrink-0 flex-col gap-3 border-t px-5 py-3">
          <FormErrors title={errorTitle} errors={error ? [error] : []} />
          <form method="dialog" className="flex flex-wrap justify-end gap-2">
            <Button ref={cancelRef} type="submit" variant="outline" disabled={pending}>
              Cancel
            </Button>
            <Button
              type="button"
              variant={destructive ? 'destructive' : 'default'}
              onClick={() => onConfirm(() => dialogRef.current?.close())}
              disabled={pending}
            >
              {pending ? pendingLabel : confirm}
            </Button>
          </form>
        </footer>
      </dialog>
    </>
  )
}
