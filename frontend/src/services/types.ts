import type { components, operations } from './openapi.generated'

type Schemas = components['schemas']

export type User = Schemas['User']
export type Role = Schemas['Document']['role']
export type LinkRole = NonNullable<Schemas['Document']['linkRole']>
export type Credentials = operations['register']['requestBody']['content']['application/json']

export type DocumentInfo = Schemas['Document']
/** One page of the document list; `nextCursor` is null on the last page. */
export interface DocumentPage {
  documents: DocumentInfo[]
  nextCursor: string | null
}
export type Member = Schemas['Member']

export type AccessRequest = Schemas['AccessRequest']
export type MemberRole = Exclude<Role, 'owner'>
export type Version = Schemas['Version']

/** Domain shape after decoding the base64 state from the wire response. */
export type VersionWithState = Omit<Schemas['VersionState'], 'state'> & { state: Uint8Array }
