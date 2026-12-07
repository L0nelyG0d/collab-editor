// Shapes from the REST API in _docs/plan.md.

export interface User {
  id: number
  username: string
}

export type Role = 'owner' | 'editor' | 'viewer'

export interface DocumentInfo {
  id: string
  title: string
  /** Username of the owner. */
  owner: string
  /** The caller's role on this document. */
  role: Role
  /** General access: null when restricted, else the role anyone signed in with the link gets. */
  linkRole?: LinkRole | null
  /** True when the caller's role comes from the link (not a member). */
  viaLink?: boolean
  /** ISO 8601 timestamp. */
  createdAt: string
  /** ISO 8601 timestamp. */
  updatedAt: string
  /** ISO 8601; set only in the owner's trash. */
  trashedAt?: string | null
}

export type LinkRole = 'viewer' | 'editor'

export interface Credentials {
  username: string
  password: string
}

export interface Member {
  username: string
  role: Role
  /** Who added them (null for the owner, or when that account is gone). */
  addedBy?: string | null
  /** ISO 8601; null for the owner. */
  addedAt?: string | null
}

export interface AccessRequest {
  username: string
  /** ISO 8601 timestamp. */
  requestedAt: string
}

/** A role the owner can give: the owner role itself is not transferable. */
export type MemberRole = Exclude<Role, 'owner'>

/** A saved, named state of a document (without the state). */
export interface Version {
  id: number
  name: string
  /** Username of whoever saved it. */
  author: string
  /** ISO 8601 timestamp. */
  createdAt: string
}

export interface VersionWithState extends Version {
  /** A Yjs update holding the whole document at that moment. */
  state: Uint8Array
}
