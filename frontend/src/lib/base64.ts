/** Standard base64 for Uint8Array (the API's encoding of Yjs states). */
export function toBase64(bytes: Uint8Array): string {
  let s = ''
  // Chunks keep String.fromCharCode under argument-count limits for large states.
  for (let i = 0; i < bytes.length; i += 0x8000) s += String.fromCharCode(...bytes.subarray(i, i + 0x8000))
  return btoa(s)
}

export function fromBase64(text: string): Uint8Array<ArrayBuffer> {
  const s = atob(text)
  const out = new Uint8Array(s.length)
  for (let i = 0; i < s.length; i++) out[i] = s.charCodeAt(i)
  return out
}
