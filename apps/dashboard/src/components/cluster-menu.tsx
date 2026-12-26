import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Trash2Icon } from 'lucide-react'
import { useId, useRef, type Ref } from 'react'
import { getListClustersQueryKey, useDeleteCluster, type Cluster } from '@/api/api.gen'
import { ChoiceGroup, type Choice } from '@/components/choice-group'
import { ConfirmDialog, type ConfirmDialogHandle } from '@/components/confirm-dialog'
import { RowMenu } from '@/components/row-menu'
import { useFieldValidity } from '@/hooks/use-field-validity'
import { nameList } from '@/lib/format'
import { validForm } from '@/lib/forms'
import { MAIN_CONTENT_ID } from '@/lib/landmarks'
import { projectsQuery } from '@/lib/projects'
import { clusterVolumesQuery, volumeNames } from '@/lib/volumes'

type How = 'roll-back' | 'forget'

const forget: Choice<How> = {
  value: 'forget',
  label: 'Delete from Velrod only',
  description: 'The cluster keeps running on your nodes, and Velrod deletes it from its records.',
}

// A cluster Velrod created goes back to its nodes as they were; one it connected keeps the nodes it came with
const choices = (cluster: Cluster): Choice<How>[] =>
  cluster.connected
    ? [
        {
          value: 'roll-back',
          label: "Remove Velrod's workers, then delete",
          description:
            'Velrod turns public traffic off, if it comes in, then removes the workers it added and set up, undoing what it changed on them. The nodes the cluster came with stay as they are, and it keeps running on them.',
        },
        {
          ...forget,
          description: 'The cluster keeps running on all its nodes, the workers Velrod added included, with what Velrod put in it. Velrod deletes it from its records.',
        },
      ]
    : [
        {
          value: 'roll-back',
          label: 'Roll back, then delete',
          description: 'Velrod undoes every change it made to the nodes while setting up the cluster, and puts them back as they were.',
        },
        forget,
      ]

// What a list does once a cluster is deleted, or its deletion starts
export type DeletionHandlers = { onDeleted: (cluster: Cluster) => void; onDeleting: (cluster: Cluster) => void }

// A cluster row's actions, whose Delete asks how to delete the cluster
export function ClusterMenu({ cluster, ...handlers }: { cluster: Cluster } & DeletionHandlers) {
  const dialogRef = useRef<ConfirmDialogHandle>(null)
  return (
    <>
      <RowMenu
        name={cluster.name}
        items={[
          {
            label: (
              <>
                <Trash2Icon aria-hidden="true" />
                Delete…
              </>
            ),
            dialogRef,
            destructive: true,
          },
        ]}
      />
      <DeleteCluster ref={dialogRef} cluster={cluster} {...handlers} />
    </>
  )
}

/**
 * What deleting the cluster means for its projects: Velrod forgets them with it. Their apps run on as the cluster does,
 * unless rolling back takes down the cluster they run on.
 */
function ItsProjects({ cluster }: { cluster: Cluster }) {
  const { data: names } = useQuery({
    ...projectsQuery(),
    select: (projects) => projects.filter((p) => p.environment.clusterId === cluster.id).map((p) => p.name),
  })
  const { data: held } = useQuery(clusterVolumesQuery(cluster.id))
  if (names?.length === 0) return null
  const data = held?.length === 0 ? '' : `, and deletes the data in ${held ? `their volumes: ${volumeNames(held)}` : 'any volumes they have'}`
  return (
    <p className="mb-4 text-pretty">
      Velrod forgets {names ? `${names.length === 1 ? 'its project' : 'its projects'}, ${nameList(names)},` : 'its projects'} with it.{' '}
      {cluster.connected
        ? 'Their apps keep running on the cluster.'
        : `Their apps keep running unless the nodes are rolled back, which takes the cluster down with them${data}.`}
    </p>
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
  onDeleting,
}: {
  ref: Ref<ConfirmDialogHandle>
  cluster: Cluster
} & DeletionHandlers) {
  const queryClient = useQueryClient()
  const remove = useDeleteCluster()
  const formRef = useRef<HTMLFormElement>(null)
  const announcerRef = useRef<HTMLDivElement>(null)
  // Marks the choice invalid only once the person tries to confirm without one, and clears it as they choose
  useFieldValidity(formRef, announcerRef)
  const id = useId()

  const confirm = () => {
    const values = validForm(formRef.current)
    return (
      values &&
      remove.mutateAsync({ clusterId: cluster.id, params: { rollBack: (values.get('how') as How) === 'roll-back' } }, {
        // What runs on the nodes may have changed since the list loaded
        onError: () => void queryClient.invalidateQueries({ queryKey: getListClustersQueryKey() }),
      })
    )
  }

  return (
    <ConfirmDialog
      ref={ref}
      title={`Delete ${cluster.name}?`}
      intro={
        cluster.connected
          ? 'Choose whether Velrod removes the workers it added before it deletes the cluster.'
          : 'Choose whether Velrod puts the nodes back as they were before it deletes the cluster.'
      }
      confirm={`Delete ${cluster.name}`}
      destructive
      errorTitle={`Velrod didn't delete ${cluster.name}.`}
      onOpen={() => formRef.current?.reset()}
      onConfirm={confirm}
      onDone={(res) => {
        if (res.status === 204) onDeleted(cluster)
        else onDeleting(cluster)
        void queryClient.invalidateQueries({ queryKey: getListClustersQueryKey() })
        // The row's menu button goes, deleted or deleting, so focus goes to the page's heading, above the notice
        document.getElementById(MAIN_CONTENT_ID)?.focus()
      }}
    >
      <ItsProjects cluster={cluster} />
      {/* Read when confirmed, so it never submits itself */}
      <form ref={formRef} onSubmit={(e) => e.preventDefault()}>
        <ChoiceGroup
          id={id}
          name="how"
          legend="How to delete it"
          choices={choices(cluster)}
          required
          constraintMessage={
            cluster.connected
              ? "Choose whether to remove Velrod's workers first."
              : 'Choose whether to roll the nodes back first.'
          }
        />
        {/* Announces errors that appear when the person leaves the choice */}
        <div ref={announcerRef} aria-live="polite" className="sr-only" />
      </form>
    </ConfirmDialog>
  )
}
