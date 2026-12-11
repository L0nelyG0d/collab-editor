import { afterEach, describe, expect, it } from 'vitest'
import type { DocumentInfo } from '../services/types'
import { offlineProfile } from './offlineProfile'

const saved: DocumentInfo = {
  id: 'a1',
  title: 'Plan',
  owner: 'amara',
  role: 'editor',
  linkRole: 'editor',
  viaLink: true,
  createdAt: '2026-12-01T10:00:00Z',
  updatedAt: '2026-12-01T10:00:00Z',
  trashedAt: null,
}

describe('offlineProfile.loadDoc', () => {
  afterEach(() => localStorage.clear())

  it('returns a saved document as it was', () => {
    offlineProfile.saveDoc(1, saved)
    expect(offlineProfile.loadDoc(1, 'a1')).toEqual(saved)
  })

  it('fills fields that an older copy left out', () => {
    const old: Partial<DocumentInfo> = { ...saved }
    delete old.linkRole
    delete old.viaLink
    delete old.trashedAt
    localStorage.setItem('collab:doc:1:a1', JSON.stringify(old))
    expect(offlineProfile.loadDoc(1, 'a1')).toEqual({ ...old, linkRole: null, viaLink: false, trashedAt: null })
  })

  it('keeps null fields as null', () => {
    offlineProfile.saveDoc(1, { ...saved, linkRole: null, viaLink: false })
    expect(offlineProfile.loadDoc(1, 'a1')).toMatchObject({ linkRole: null, viaLink: false, trashedAt: null })
  })

  it('returns null when nothing is saved', () => {
    expect(offlineProfile.loadDoc(1, 'missing')).toBeNull()
  })
})
