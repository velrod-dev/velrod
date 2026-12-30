import { useId, useImperativeHandle, useRef, useState, type ReactNode, type Ref } from 'react'
import { FormErrors } from '@/components/form-field'
import { Button } from '@/components/ui/button'
import { MAIN_CONTENT_ID } from '@/lib/landmarks'
import { cn } from '@/lib/utils'

// Opens the dialog from elsewhere, such as an item in a menu
export type ConfirmDialogHandle = { open: () => void }

// A modal's box, for every dialog that asks or tells something over the page. In the top layer it still inherits from
// where it sits, like a table cell's alignment and no wrapping.
export const modalClass =
  'm-auto max-h-[min(52rem,calc(100dvh-2rem))] w-[min(34rem,calc(100%-2rem))] flex-col rounded-xl bg-popover text-start text-sm whitespace-normal text-popover-foreground ring-1 ring-foreground/10 border border-transparent backdrop:bg-black/50 open:flex'

// What to focus once a dialog closes: whatever opened it, or for an item in a menu, which goes as the menu closes, the menu's
// button. A context menu has none, so the page's content stands in
function openerOf(from: Element | null) {
  const menu = from?.closest('[role=menu]')
  const opener = menu ? (document.getElementById(menu.getAttribute('aria-labelledby') ?? '') ?? document.getElementById(MAIN_CONTENT_ID)) : from
  return opener instanceof HTMLElement ? opener : null
}

// A footer button, whose label can name something long, so it wraps inside the dialog rather than running past it
const footerButton = 'h-auto min-h-8 max-w-full py-1.5 whitespace-normal aria-disabled:opacity-50'

/**
 * A button that opens a modal asking to confirm what it starts. Cancel, the safe choice, takes focus; Esc, and clicking
 * outside where browsers support closedby, cancel too. onConfirm starts the work and returns its promise: the dialog
 * shows it's under way, then closes once it's done and hands onDone the result, or says why it failed and stays open.
 * Returning nothing, as when its form isn't filled in, leaves it as it is. Without a label there's no button, and ref
 * opens it. One that's a form to fill in names it: it opens on the form's first field instead, and Enter in one confirms.
 */
export function ConfirmDialog<T>({
  ref,
  label,
  variant = 'outline',
  title,
  intro,
  children,
  confirm,
  pendingLabel = 'Starting…',
  destructive = false,
  errorTitle,
  formId,
  onOpen,
  onConfirm,
  onDone,
  onClose,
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
  errorTitle: string
  // The form among children that confirming submits
  formId?: string
  // As it opens, to start its contents afresh
  onOpen?: () => void
  onConfirm: () => Promise<T> | undefined
  // Once it's closed after what it started is done, as for moving focus to what's changed
  onDone?: (result: T) => void
  // However it closes, as for moving focus when the button that opened it is gone
  onClose?: () => void
}) {
  const dialogRef = useRef<HTMLDialogElement>(null)
  const cancelRef = useRef<HTMLButtonElement>(null)
  const openerRef = useRef<HTMLElement>(null)
  const titleId = useId()
  const [pending, setPending] = useState(false)
  const [error, setError] = useState<string>()

  const open = () => {
    setError(undefined)
    openerRef.current = openerOf(document.activeElement)
    onOpen?.()
    dialogRef.current?.showModal()
    // React's autoFocus doesn't write the attribute showModal() looks for. A group of radios is entered at the one chosen
    const field = formId && document.getElementById(formId)?.querySelector<HTMLElement>('input:checked, input:not([type=radio]), select')
    const first = field || cancelRef.current
    first?.focus()
  }
  useImperativeHandle(ref, () => ({ open }))

  const start = () => {
    if (pending) return
    const work = onConfirm()
    if (!work) return
    setError(undefined)
    setPending(true)
    work.then(
      (result) => {
        setPending(false)
        dialogRef.current?.close()
        onDone?.(result)
      },
      (err: unknown) => {
        setPending(false)
        // An API error's message is the problem's detail
        setError(err instanceof Error ? err.message : String(err))
      },
    )
  }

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
        onClose={() => {
          onClose?.()
          // The browser went back to what had focus, unless that's gone, which leaves it in here. Nobody else may have moved it
          const at = document.activeElement
          if (at === document.body || dialogRef.current?.contains(at)) openerRef.current?.focus()
        }}
        // Clicking outside closes it too, where browsers support closedby; Esc does everywhere
        {...({ closedby: 'any' } as object)}
        className={modalClass}
      >
        {/* On a screen too short for more, as when zoomed in, the header scrolls with the body rather than leave it a slit */}
        <div className="scroll-shadow-y flex min-h-0 flex-1 flex-col [@media(max-height:28rem)]:overflow-y-auto [@media(max-height:28rem)]:overscroll-contain">
          {/* With no body, the footer's border alone divides it */}
          <header className={cn('flex shrink-0 flex-col gap-1 px-5 py-4', children && 'border-b')}>
            <h1 id={titleId} className="text-base font-medium">
              {title}
            </h1>
            <p className="text-muted-foreground">{intro}</p>
          </header>
          {children ? (
            <div
              onSubmit={formId ? start : undefined}
              className="scroll-shadow-y min-h-0 flex-1 overflow-y-auto overscroll-contain [@media(max-height:28rem)]:flex-none [@media(max-height:28rem)]:overflow-visible"
            >
              <div className="flex flex-col gap-3 px-5 py-4">{children}</div>
            </div>
          ) : null}
        </div>
        <footer className="flex shrink-0 flex-col gap-3 border-t px-5 py-3">
          <FormErrors title={errorTitle} errors={error ? [error] : []} />
          {/* Not disabled while it's under way, which would drop focus: Cancel waits, and a second confirm does nothing */}
          <form method="dialog" className="flex flex-wrap justify-end gap-2" onSubmit={(e) => pending && e.preventDefault()}>
            <Button ref={cancelRef} type="submit" variant="outline" aria-disabled={pending} className={footerButton}>
              Cancel
            </Button>
            <Button
              type={formId ? 'submit' : 'button'}
              form={formId}
              variant={destructive ? 'destructive' : 'default'}
              onClick={formId ? undefined : start}
              aria-disabled={pending}
              className={footerButton}
            >
              {pending ? pendingLabel : confirm}
            </Button>
          </form>
        </footer>
      </dialog>
    </>
  )
}
