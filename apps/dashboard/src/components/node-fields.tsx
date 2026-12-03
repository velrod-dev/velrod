import { TextField } from '@/components/form-field'
import { identifierInput, nodeLabels } from '@/lib/forms'

type Key = keyof typeof nodeLabels

const octet = '(25[0-5]|2[0-4][0-9]|1[0-9]{2}|[1-9]?[0-9])'

/**
 * A node's name and how Velrod reaches it over SSH. Controls are named after the API's field paths, with namePrefix
 * in front (like nodes[0].), so useServerErrors can find them. Compact drops the hints, for nodes after the first
 * whose fields were already explained.
 */
export function NodeFields({
  idPrefix,
  namePrefix = '',
  nameHint,
  internalIp = false,
  internalIpHint,
  compact = false,
  defaults = {},
  errors,
  onEdit,
}: {
  idPrefix: string
  namePrefix?: string
  nameHint?: string
  // Shows the optional internal IP field
  internalIp?: boolean
  internalIpHint?: string
  compact?: boolean
  // Starting values, like an SSH user carried over from the previous node
  defaults?: { name?: string; sshPort?: string; sshUser?: string }
  errors: Record<string, string>
  onEdit: (name: string) => void
}) {
  const hint = (text?: string) => (compact ? undefined : text)
  const field = (key: Key) => ({
    id: `${idPrefix}-${key}`,
    name: namePrefix + key,
    label: nodeLabels[key],
    serverError: errors[namePrefix + key],
    onEdit,
    ...identifierInput,
  })

  return (
    <>
      <TextField
        {...field('name')}
        hint={hint(nameHint)}
        defaultValue={defaults.name}
        constraintMessage="Use 1 to 63 lowercase letters, digits or hyphens, starting and ending with a letter or digit."
        maxLength={63}
        pattern="[a-z0-9]([a-z0-9\-]*[a-z0-9])?"
        enterKeyHint="next"
      />
      <TextField
        {...field('address')}
        hint={hint('The host name or IP address Velrod connects to, without a port.')}
        constraintMessage="Enter a host name or an IP address."
        maxLength={253}
        enterKeyHint="next"
      />
      <TextField
        {...field('sshPort')}
        hint={hint('The port the SSH server listens on, usually 22.')}
        constraintMessage="Enter a port number from 1 to 65535."
        defaultValue={defaults.sshPort ?? '22'}
        inputMode="numeric"
        maxLength={5}
        pattern="([1-9][0-9]{0,3}|[1-5][0-9]{4}|6[0-4][0-9]{3}|65[0-4][0-9]{2}|655[0-2][0-9]|6553[0-5])"
        enterKeyHint="next"
      />
      <TextField
        {...field('sshUser')}
        hint={hint('The Linux user Velrod logs in as. It must be root or have passwordless sudo.')}
        defaultValue={defaults.sshUser}
        constraintMessage="Enter a Linux user name: lowercase letters, digits, underscores or hyphens, starting with a letter or an underscore."
        maxLength={32}
        pattern="[a-z_][a-z0-9_\-]{0,31}"
        enterKeyHint={internalIp ? 'next' : 'done'}
      />
      {internalIp ? (
        <TextField
          {...field('internalIp')}
          optional
          hint={hint(internalIpHint)}
          constraintMessage="Enter an IPv4 address, like 192.168.1.10."
          inputMode="decimal"
          maxLength={15}
          pattern={`(${octet}\\.){3}${octet}`}
          enterKeyHint="done"
        />
      ) : null}
    </>
  )
}
