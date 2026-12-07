// Links to files: reading the ones a user pastes, writing the ones a user copies.

// Accepts ipfs://CID, /ipfs/CID, a gateway URL or a bare CID. The name is
// what the link says the file is called, which most links do not.
export function parseLink (text) {
  const input = text.trim()
  let path = ''
  let name = ''
  try {
    const url = new URL(input)
    name = url.searchParams.get('filename') || ''
    const subdomain = url.hostname.match(/^([a-z0-9]+)\.ipfs\./i)
    if (url.protocol === 'ipfs:') path = `/ipfs/${url.host}${url.pathname}`
    else if (url.pathname.startsWith('/ipfs/')) path = url.pathname
    else if (subdomain) path = `/ipfs/${subdomain[1]}${url.pathname}`
  } catch {
    if (/^\/ipfs\/\S+$/.test(input)) path = input
    else if (/^[A-Za-z0-9]{40,}$/.test(input)) path = `/ipfs/${input}`
  }
  if (!path) return null
  path = decodeURI(path).replace(/\/+$/, '')
  const parts = path.split('/')
  if (!name && parts.length > 3) name = parts[parts.length - 1]
  return { path, name }
}

// A link to pass on. Through a public gateway it opens in any browser,
// without one it needs a browser or a node that knows IPFS.
export function shareLink (gateway, cid) {
  if (!gateway) return `ipfs://${cid}`
  // a host name is not case sensitive and its parts end at 63 characters,
  // the gateway redirects every other CID from the path to its host name
  return /^[a-z0-9]{1,63}$/.test(cid)
    ? `https://${cid}.ipfs.${gateway}`
    : `https://${gateway}/ipfs/${cid}`
}
