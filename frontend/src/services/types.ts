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
  /** ISO 8601 timestamp. */
  createdAt: string
  /** ISO 8601 timestamp. */
  updatedAt: string
}

export interface Credentials {
  username: string
  password: string
}
