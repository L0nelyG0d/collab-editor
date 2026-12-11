import type { components, operations } from './openapi.generated'

type Schemas = components['schemas']
type OptionalFields<T, K extends keyof T> = Omit<T, K> & Partial<Pick<T, K>>

export type User = Schemas['User']
export type Role = Schemas['Document']['role']
export type LinkRole = NonNullable<Schemas['Document']['linkRole']>
export type Credentials = operations['register']['requestBody']['content']['application/json']

// Until #64 is resolved, preserve fields that existing frontend callers can omit.
export type DocumentInfo = OptionalFields<Schemas['Document'], 'linkRole' | 'viaLink' | 'trashedAt'>
export type Member = OptionalFields<Schemas['Member'], 'addedBy' | 'addedAt'>

export type AccessRequest = Schemas['AccessRequest']
export type MemberRole = Exclude<Role, 'owner'>
export type Version = Schemas['Version']

/** Domain shape after decoding the base64 state from the wire response. */
export type VersionWithState = Omit<Schemas['VersionState'], 'state'> & { state: Uint8Array }
