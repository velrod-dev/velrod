import { useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { ChoiceGroup, type Choice } from '@/components/choice-group'
import { FieldErrorText, TextField } from '@/components/form-field'
import { Field, FieldDescription, FieldLabel } from '@/components/ui/field'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'
import { identifierInput } from '@/lib/forms'
import { fieldSelect } from '@/lib/styles'
import { nodeOption, volumeOptionsQuery, volumesQuery, whereIs, type VolumePlace } from '@/lib/volumes'

// What useApiForm gives a form's fields, by name
export type FormField = (name: string) => { serverError?: string; onEdit?: (name: string) => void }

/**
 * What a new volume is: the folder it's mounted at, and where its data goes. A node's disk is the usual place, so the
 * others are offered only where there are any: a storage class of the cluster, or a volume the project kept. The fields
 * are read as the form is submitted, with newVolumeOf.
 */
export function VolumeFields({
  id,
  prefix = '',
  projectId,
  path,
  onPath,
  pathHint = 'Where the image keeps its data, such as /data. What it writes anywhere else is lost when its replica is replaced.',
  field,
}: {
  id: string
  // Before each field's name, as the API names it, such as volumes[0].
  prefix?: string
  projectId: string
  path: string
  onPath: (path: string) => void
  pathHint?: string
  field: FormField
}) {
  const options = useQuery(volumeOptionsQuery(projectId))
  const { data: kept = [] } = useQuery({
    ...volumesQuery(),
    select: (list) => list.filter((v) => v.projectId === projectId && !v.serviceId && !v.deleting),
  })
  const classes = options.data?.storageClasses ?? []
  const [chosen, setPlace] = useState<VolumePlace>('node')
  const choices: Choice<VolumePlace>[] = [
    { value: 'node', label: "On a node's disk", description: 'It takes what it needs of the disk. Only that node can run the service from then on.' },
    ...(classes.length > 0
      ? [{ value: 'class' as const, label: 'On a disk of a storage class', description: 'A disk of its own, of the size you ask for, from what your cluster has set up.' }]
      : []),
    ...(kept.length > 0
      ? [{ value: 'kept' as const, label: 'In a volume the project kept', description: 'With what was in it when its service was deleted.' }]
      : []),
  ]
  const place = choices.some((c) => c.value === chosen) ? chosen : 'node'
  return (
    <div className="flex flex-col gap-5">
      <TextField
        id={`${id}-path`}
        name={`${prefix}path`}
        label="Folder in the container"
        hint={pathHint}
        maxLength={256}
        pattern="/.*[^\/].*"
        {...identifierInput}
        className="font-mono"
        placeholder="/data"
        constraintMessage="Enter a folder's full path, such as /data."
        value={path}
        onChange={(e) => onPath(e.currentTarget.value)}
        {...field(`${prefix}path`)}
      />
      {choices.length > 1 ? (
        <ChoiceGroup<VolumePlace> id={`${id}-place`} name={`${prefix}place`} legend="Where its data goes" choices={choices} defaultValue="node" onChoose={setPlace} />
      ) : null}
      {place === 'node' ? (
        <Picker
          id={`${id}-node`}
          name={`${prefix}nodeId`}
          label="Node"
          hint={
            options.isError
              ? "Velrod couldn't read the cluster's nodes and storage classes to choose from, so the deploy picks the node."
              : (options.data?.problem ?? 'It stays on this node for good, so pick one with room to grow.')
          }
          error={field(`${prefix}nodeId`).serverError}
          onEdit={field(`${prefix}nodeId`).onEdit}
        >
          <NativeSelectOption value="">
            {options.isPending ? 'Whichever has the most free disk (reading the nodes…)' : 'Whichever has the most free disk'}
          </NativeSelectOption>
          {options.data?.nodes.map((n) => (
            <NativeSelectOption key={n.id} value={n.id} disabled={!!n.problem}>
              {nodeOption(n)}
            </NativeSelectOption>
          ))}
        </Picker>
      ) : place === 'class' ? (
        <>
          <Picker
            id={`${id}-class`}
            name={`${prefix}storageClass`}
            label="Storage class"
            hint="What makes the disk, and decides which nodes can reach it."
            defaultValue={classes.find((c) => c.default)?.name}
            error={field(`${prefix}storageClass`).serverError}
            onEdit={field(`${prefix}storageClass`).onEdit}
          >
            {classes.map((c) => (
              <NativeSelectOption key={c.name} value={c.name}>
                {c.name}
                {c.default ? ", the cluster's default" : ''}
                {c.grows ? '' : ", which can't grow later"}
              </NativeSelectOption>
            ))}
          </Picker>
          <TextField
            id={`${id}-size`}
            name={`${prefix}sizeGiB`}
            label="Size, in GiB"
            type="number"
            inputMode="numeric"
            min={1}
            max={65536}
            step={1}
            defaultValue={10}
            className="w-40"
            constraintMessage="Enter from 1 to 65536 GiB."
            {...field(`${prefix}sizeGiB`)}
          />
        </>
      ) : (
        <Picker
          id={`${id}-kept`}
          name={`${prefix}volumeId`}
          label="Volume"
          hint="The service gets it as it was left."
          error={field(`${prefix}volumeId`).serverError}
          onEdit={field(`${prefix}volumeId`).onEdit}
        >
          {kept.map((v) => (
            <NativeSelectOption key={v.id} value={v.id}>
              {v.name}, {whereIs(v)}
            </NativeSelectOption>
          ))}
        </Picker>
      )}
    </div>
  )
}

// A labelled select, with what the server said of what was picked
function Picker({
  id,
  name,
  label,
  hint,
  defaultValue,
  error,
  onEdit,
  children,
}: {
  id: string
  name: string
  label: string
  hint: string
  defaultValue?: string
  error?: string
  onEdit?: (name: string) => void
  children: React.ReactNode
}) {
  return (
    <Field>
      <FieldLabel htmlFor={id}>{label}</FieldLabel>
      <FieldDescription id={`${id}-hint`}>{hint}</FieldDescription>
      <NativeSelect
        id={id}
        name={name}
        defaultValue={defaultValue}
        aria-describedby={error ? `${id}-hint ${id}-error` : `${id}-hint`}
        aria-invalid={error ? true : undefined}
        onChange={() => onEdit?.(name)}
        className={fieldSelect}
      >
        {children}
      </NativeSelect>
      <FieldErrorText id={`${id}-error`} className={error ? 'flex' : ''}>
        {error}
      </FieldErrorText>
    </Field>
  )
}
