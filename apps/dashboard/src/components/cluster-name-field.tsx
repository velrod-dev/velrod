import type { ReactNode } from 'react'
import { TextField } from '@/components/form-field'
import { identifierInput } from '@/lib/forms'

export const clusterNameLabel = 'Cluster name'

// The name Velrod shows a cluster by, under the API's name for the field, as the API checks it
export function ClusterNameField({
  hint,
  serverError,
  onEdit,
  defaultValue,
}: {
  hint: ReactNode
  serverError?: string
  onEdit: (name: string) => void
  defaultValue?: string
}) {
  return (
    <TextField
      id="cluster-name"
      name="name"
      label={clusterNameLabel}
      hint={hint}
      constraintMessage="Use 1 to 63 letters, digits, hyphens, underscores or dots, starting and ending with a letter or digit."
      serverError={serverError}
      onEdit={onEdit}
      defaultValue={defaultValue}
      maxLength={63}
      pattern="[A-Za-z0-9]([A-Za-z0-9._\-]*[A-Za-z0-9])?"
      enterKeyHint="next"
      {...identifierInput}
    />
  )
}
