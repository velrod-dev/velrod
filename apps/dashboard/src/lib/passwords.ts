// The fewest characters a password can have, as the server's rule has it
export const minPasswordLength = 8

// Whether a password is long enough, counting characters as the server does: code points, once composed (NFC)
export const longEnough = (password: string) => [...password.normalize('NFC')].length >= minPasswordLength
