import { useQueryClient } from '@tanstack/react-query'
import { Trash2Icon } from 'lucide-react'
import { useId, useRef, useState, type Ref } from 'react'
import { getListClustersQueryKey, useDeleteNode, type Node, type Rollback } from '@/api/api.gen'
import { ChoiceGroup, type Choice } from '@/components/choice-group'
import { ConfirmDialog, type ConfirmDialogHandle } from '@/components/confirm-dialog'
import { RowMenu } from '@/components/row-menu'
import { useFieldValidity } from '@/hooks/use-field-validity'
import { MAIN_CONTENT_ID } from '@/lib/landmarks'
import { checkedOnly } from '@/lib/nodes'

type How = 'roll-back' | 'forget'

function choices(node: Node): Choice<How>[] {
  const stopped = node.status === 'rollback-failed' || node.status === 'rolling-back'
  // One a connected cluster came with has nothing of Velrod's to undo: it leaves the cluster as kubeadm removes a node
  if (node.connected) {
    return [
      {
        value: 'roll-back',
        label: 'Take out of the cluster, then remove',
        description: `${stopped ? 'Velrod picks up where the last removal stopped. ' : ''}Velrod moves its Pods to the other nodes, resets it with kubeadm reset and deletes its Node from ${node.clusterName}. Its packages, runtime and settings stay as they are.`,
      },
      {
        value: 'forget',
        label: 'Remove from Velrod only',
        description: `It stays in ${node.clusterName} as it is, and Velrod removes it from its records.`,
      },
    ]
  }
  const joined = !checkedOnly.has(node.status)
  return [
    {
      value: 'roll-back',
      label: 'Roll back, then remove',
      description: stopped
        ? "Velrod undoes what's left of the changes it made to it, picking up where the last rollback stopped, and puts it back as it was."
        : joined
          ? `Velrod moves its Pods to the other nodes and takes it out of ${node.clusterName}, then undoes every change it made to it, and puts it back as it was.`
          : 'Velrod undoes any fixes it ran on it, and puts it back as it was.',
    },
    {
      value: 'forget',
      label: 'Remove from Velrod only',
      description: joined
        ? `It stays in ${node.clusterName} as it is, and Velrod removes it from its records.`
        : 'It stays as it is, and Velrod removes it from its records.',
    },
  ]
}

/**
 * The dialog that asks how to remove a worker: roll it back first, or only forget it. Neither is chosen to begin with,
 * so removing takes a deliberate choice. With a label it brings its own button; without, ref opens it.
 */
export function RemoveNode({
  ref,
  label,
  node,
  onRemoved,
  onRemoving,
}: {
  ref?: Ref<ConfirmDialogHandle>
  label?: string
  node: Node
  onRemoved: () => void
  // Gets the rollback that removes the node once it's done
  onRemoving: (rollback: Rollback) => void
}) {
  const queryClient = useQueryClient()
  const remove = useDeleteNode()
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
      { nodeId: node.id, params: { rollBack: how === 'roll-back' } },
      {
        onSuccess: (res) => {
          void queryClient.invalidateQueries({ queryKey: getListClustersQueryKey() })
          closeRef.current?.()
          if (res.status === 204) onRemoved()
          else if (res.status === 202) onRemoving(res.data)
        },
        onError: (err) => {
          // What runs on the node may have changed since it loaded
          void queryClient.invalidateQueries({ queryKey: getListClustersQueryKey() })
          setError(err.problem?.detail ?? err.message)
        },
      },
    )
  }

  return (
    <ConfirmDialog
      ref={ref}
      label={label}
      title={`Remove ${node.name}?`}
      intro={
        node.connected
          ? `Choose whether Velrod takes ${node.name} out of ${node.clusterName} before removing it.`
          : `Choose whether Velrod puts ${node.name} back as it was before removing it.`
      }
      confirm={`Remove ${node.name}`}
      destructive
      pending={remove.isPending}
      error={error}
      errorTitle={`Velrod didn't remove ${node.name}.`}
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
          legend="How to remove it"
          choices={choices(node)}
          required
          constraintMessage={
            node.connected ? 'Choose whether to take the node out of the cluster first.' : 'Choose whether to roll the node back first.'
          }
        />
        {/* Announces errors that appear when the person leaves the choice */}
        <div ref={announcerRef} aria-live="polite" className="sr-only" />
      </form>
    </ConfirmDialog>
  )
}

// What a list does once a worker is removed, or its removal starts
export type RemovalHandlers = { onRemoved: (node: Node) => void; onRemoving: (node: Node) => void }

// A worker row's actions, whose Remove asks how to remove it
export function NodeMenu({ node, onRemoved, onRemoving }: { node: Node } & RemovalHandlers) {
  const dialogRef = useRef<ConfirmDialogHandle>(null)
  // The row's menu button goes, removed or removing, so focus goes to the page's heading, above the notice
  const focusHeading = () => document.getElementById(MAIN_CONTENT_ID)?.focus()
  return (
    <>
      <RowMenu
        name={node.name}
        items={[
          {
            label: (
              <>
                <Trash2Icon aria-hidden="true" />
                Remove…
              </>
            ),
            dialogRef,
            destructive: true,
          },
        ]}
      />
      <RemoveNode
        ref={dialogRef}
        node={node}
        onRemoved={() => {
          onRemoved(node)
          focusHeading()
        }}
        onRemoving={() => {
          onRemoving(node)
          focusHeading()
        }}
      />
    </>
  )
}
