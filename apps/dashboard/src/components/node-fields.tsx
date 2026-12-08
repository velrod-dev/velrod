import { TextField } from '@/components/form-field'
import { identifierInput, nodeLabels } from '@/lib/forms'

type Key = keyof typeof nodeLabels

const octet = '(25[0-5]|2[0-4][0-9]|1[0-9]{2}|[1-9]?[0-9])'

/**
 * Controls are named after the API's field paths, with namePrefix in front (like nodes[0].), so useServerErrors can
 * find them. Compact drops the hints, for nodes after the first whose fields were already explained.
 */
type FieldsProps = {
  idPrefix: string
  namePrefix?: string
  compact?: boolean
  errors: Record<string, string>
  onEdit: (name: string) => void
}

const fieldProps = ({ idPrefix, namePrefix = '', errors, onEdit }: FieldsProps, key: Key) => ({
  id: `${idPrefix}-${key}`,
  name: namePrefix + key,
  label: nodeLabels[key],
  serverError: errors[namePrefix + key],
  onEdit,
  ...identifierInput,
})

// A node's name, how Velrod reaches it over SSH and, if asked for, the IP it uses inside the cluster
export function NodeFields({
  nameHint,
  internalIp = false,
  internalIpHint,
  ...props
}: FieldsProps & {
  nameHint?: string
  // Shows the optional internal IP field
  internalIp?: boolean
  internalIpHint?: string
}) {
  const hint = (text?: string) => (props.compact ? undefined : text)
  return (
    <>
      <TextField
        {...fieldProps(props, 'name')}
        hint={hint(nameHint)}
        constraintMessage="Use 1 to 63 lowercase letters, digits or hyphens, starting and ending with a letter or digit."
        maxLength={63}
        pattern="[a-z0-9]([a-z0-9\-]*[a-z0-9])?"
        enterKeyHint="next"
      />
      <LoginFields {...props} lastField={!internalIp} />
      {internalIp ? (
        <TextField
          {...fieldProps(props, 'internalIp')}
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

type LoginKey = 'address' | 'sshPort' | 'sshUser'

/**
 * Where and as whom Velrod logs in to a server over SSH, prefilled with defaults where given. lastField says the SSH
 * user ends the form, for its Enter key.
 */
export function LoginFields({
  lastField = true,
  defaults = {},
  ...props
}: FieldsProps & { lastField?: boolean; defaults?: Partial<Record<LoginKey, string>> }) {
  const hint = (text: string) => (props.compact ? undefined : text)
  return (
    <>
      <TextField
        {...fieldProps(props, 'address')}
        hint={hint('The host name or IP address Velrod connects to, without a port.')}
        constraintMessage="Enter a host name or an IP address."
        defaultValue={defaults.address}
        maxLength={253}
        enterKeyHint="next"
      />
      <TextField
        {...fieldProps(props, 'sshPort')}
        hint={hint('The port the SSH server listens on, usually 22.')}
        constraintMessage="Enter a port number from 1 to 65535."
        defaultValue={defaults.sshPort ?? '22'}
        inputMode="numeric"
        maxLength={5}
        pattern="([1-9][0-9]{0,3}|[1-5][0-9]{4}|6[0-4][0-9]{3}|65[0-4][0-9]{2}|655[0-2][0-9]|6553[0-5])"
        enterKeyHint="next"
      />
      <TextField
        {...fieldProps(props, 'sshUser')}
        hint={hint('The Linux user Velrod logs in as. It must be root or have passwordless sudo.')}
        constraintMessage="Enter a Linux user name: lowercase letters, digits, underscores or hyphens, starting with a letter or an underscore."
        defaultValue={defaults.sshUser}
        maxLength={32}
        pattern="[a-z_][a-z0-9_\-]{0,31}"
        enterKeyHint={lastField ? 'done' : 'next'}
      />
    </>
  )
}
