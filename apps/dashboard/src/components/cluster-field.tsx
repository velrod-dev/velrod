import type { Cluster } from '@/api/api.gen'
import { ChoiceGroup, type Choice } from '@/components/choice-group'
import { FieldErrorText } from '@/components/form-field'
import { Field, FieldDescription, FieldLabel } from '@/components/ui/field'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { cniLabels, nodeSummary, runtimeLabels } from '@/lib/clusters'
import { fieldSelect } from '@/lib/styles'
import { cn } from '@/lib/utils'

// Up to this many clusters show as cards, so each one's details are visible; past it a select takes less room
const maxClusterCards = 5

// A cluster as a card: its name, with how it's built and its nodes
const clusterChoice = (cluster: Cluster): Choice<string> => ({
  value: cluster.id,
  label: cluster.name,
  description: `Kubernetes ${cluster.kubernetesVersion} with ${runtimeLabels[cluster.containerRuntime]} and ${cniLabels[cluster.cni]}. ${nodeSummary(cluster.nodes)}.`,
})

type ClusterFieldProps = {
  id: string
  label: string
  hint: string
  clusters: Cluster[]
  constraintMessage: string
  // Set when the server rejected the submitted cluster
  serverError?: string
  onEdit: (name: string) => void
}

/**
 * The cluster a form is for, as its clusterId: cards while there are a few, so each one's details are visible, or a
 * select past that. The only cluster there is is chosen already.
 */
export function ClusterField({ id, label, hint, clusters, constraintMessage, serverError, onEdit }: ClusterFieldProps) {
  const only = clusters.length === 1 ? clusters[0].id : undefined
  if (clusters.length > maxClusterCards) {
    return (
      <ClusterSelect
        {...{ id, label, hint, clusters, constraintMessage, serverError, onEdit }}
        defaultValue={only}
      />
    )
  }
  return (
    <ChoiceGroup
      id={id}
      name="clusterId"
      legend={label}
      hint={hint}
      choices={clusters.map(clusterChoice)}
      defaultValue={only}
      required
      constraintMessage={constraintMessage}
      className="sm:grid-cols-2"
    />
  )
}

// A native select, so it takes part in the form's own validation like the inputs do
function ClusterSelect({
  id,
  label,
  hint,
  clusters,
  constraintMessage,
  serverError,
  onEdit,
  defaultValue,
}: ClusterFieldProps & { defaultValue?: string }) {
  const message = serverError ?? constraintMessage
  return (
    <Field>
      <FieldLabel htmlFor={id}>{label}</FieldLabel>
      <FieldDescription id={`${id}-hint`}>{hint}</FieldDescription>
      <NativeSelect
        id={id}
        name="clusterId"
        required
        defaultValue={defaultValue ?? ''}
        aria-describedby={`${id}-hint`}
        data-error={`${id}-error`}
        className={cn('peer', fieldSelect)}
        onInput={() => onEdit('clusterId')}
        onInvalid={(e) => {
          if (!e.currentTarget.validity.customError) e.currentTarget.setCustomValidity(message)
        }}
      >
        <NativeSelectOption value="">Choose a cluster</NativeSelectOption>
        {clusters.map((c) => (
          <NativeSelectOption key={c.id} value={c.id}>
            {c.name}
          </NativeSelectOption>
        ))}
      </NativeSelect>
      {/* The select sits in a wrapper, so the wrapper is the peer that reveals this */}
      <FieldErrorText id={`${id}-error`} className="peer-has-[select:user-invalid]:flex">
        {message}
      </FieldErrorText>
    </Field>
  )
}
