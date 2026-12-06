import { useQueryClient } from '@tanstack/react-query'
import { EllipsisIcon, Trash2Icon } from 'lucide-react'
import { useId, useRef, useState, type Ref } from 'react'
import { getListClustersQueryKey, useDeleteCluster, type Cluster } from '@/api/api.gen'
import { ChoiceGroup, type Choice } from '@/components/choice-group'
import { ConfirmDialog, type ConfirmDialogHandle } from '@/components/confirm-dialog'
import { Button } from '@/components/ui/button'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { useFieldValidity } from '@/hooks/use-field-validity'
import { MAIN_CONTENT_ID } from '@/lib/landmarks'

type How = 'roll-back' | 'forget'

const choices: Choice<How>[] = [
  {
    value: 'roll-back',
    label: 'Roll back, then delete',
    description: 'Velrod undoes every change it made to the nodes while setting up the cluster, and puts them back as they were.',
  },
  {
    value: 'forget',
    label: 'Delete from Velrod only',
    description: 'The cluster keeps running on your nodes, and Velrod deletes it from its records.',
  },
]

/**
 * A cluster row's actions: a button that opens a menu, whose Delete asks how to delete the cluster. onDeleted gets what
 * to tell the person.
 */
export function ClusterMenu({ cluster, onDeleted }: { cluster: Cluster; onDeleted: (message: string) => void }) {
  const dialogRef = useRef<ConfirmDialogHandle>(null)
  const triggerRef = useRef<HTMLButtonElement>(null)
  // Delete opens the dialog once the menu has closed
  const deleteChosen = useRef(false)

  return (
    <>
      <DropdownMenu
        onOpenChangeComplete={(open) => {
          if (open || !deleteChosen.current) return
          deleteChosen.current = false
          // A menu closed by a pointer leaves focus nowhere, so the dialog would have nothing to return it to
          triggerRef.current?.focus()
          dialogRef.current?.open()
        }}
      >
        <DropdownMenuTrigger ref={triggerRef} render={<Button variant="ghost" size="icon-sm" />}>
          <EllipsisIcon aria-hidden="true" />
          <span className="sr-only">Actions for {cluster.name}</span>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          <DropdownMenuItem variant="destructive" onClick={() => (deleteChosen.current = true)}>
            <Trash2Icon aria-hidden="true" />
            Delete…
          </DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
      <DeleteCluster ref={dialogRef} cluster={cluster} onDeleted={onDeleted} />
    </>
  )
}

/**
 * The dialog that asks how to delete the cluster: roll the nodes back first, or only forget the cluster. Neither is
 * chosen to begin with, so deleting takes a deliberate choice.
 */
function DeleteCluster({
  ref,
  cluster,
  onDeleted,
}: {
  ref: Ref<ConfirmDialogHandle>
  cluster: Cluster
  onDeleted: (message: string) => void
}) {
  const queryClient = useQueryClient()
  const remove = useDeleteCluster()
  const [error, setError] = useState<string>()
  const formRef = useRef<HTMLFormElement>(null)
  const announcerRef = useRef<HTMLDivElement>(null)
  // Marks the choice invalid only once the person tries to confirm without one, and clears it as they choose
  useFieldValidity(formRef, announcerRef)
  const closeRef = useRef<() => void>(undefined)
  const id = useId()

  const submit = (how: How) => {
    setError(undefined)
    remove.mutate(
      { clusterId: cluster.id, params: { rollBack: how === 'roll-back' } },
      {
        onSuccess: (res) => {
          onDeleted(
            res.status === 204
              ? `Deleted ${cluster.name}.`
              : `Deleting ${cluster.name}: Velrod rolls its nodes back first. Its page shows how that goes.`,
          )
          void queryClient.invalidateQueries({ queryKey: getListClustersQueryKey() })
          closeRef.current?.()
          // The row's menu button goes, deleted or deleting, so focus goes to the page's heading, above the notice
          document.getElementById(MAIN_CONTENT_ID)?.focus()
        },
        onError: (err) => {
          // What runs on the nodes may have changed since the list loaded
          void queryClient.invalidateQueries({ queryKey: getListClustersQueryKey() })
          setError(err.problem?.detail ?? err.message)
        },
      },
    )
  }

  return (
    <ConfirmDialog
      ref={ref}
      title={`Delete ${cluster.name}?`}
      intro="Choose whether Velrod puts the nodes back as they were before it deletes the cluster."
      confirm={`Delete ${cluster.name}`}
      destructive
      pending={remove.isPending}
      error={error}
      errorTitle={`Velrod didn't delete ${cluster.name}.`}
      onOpen={() => {
        setError(undefined)
        formRef.current?.reset()
      }}
      onConfirm={(close) => {
        closeRef.current = close
        // Submitting checks the choice is made, marking the group and focusing it if not
        formRef.current?.requestSubmit()
      }}
    >
      <form
        ref={formRef}
        onSubmit={(e) => {
          e.preventDefault()
          submit(new FormData(e.currentTarget).get('how') as How)
        }}
      >
        <ChoiceGroup
          id={id}
          name="how"
          legend="How to delete it"
          choices={choices}
          required
          constraintMessage="Choose whether to roll the nodes back first."
        />
        {/* Announces errors that appear when the person leaves the choice */}
        <div ref={announcerRef} aria-live="polite" className="sr-only" />
      </form>
    </ConfirmDialog>
  )
}
