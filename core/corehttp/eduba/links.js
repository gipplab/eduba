// Links to files: reading the ones a user pastes, writing the ones a user copies.

const LOCAL = /^(localhost|.+\.localhost|127(\.\d+){3}|\[?::1\]?)$/ // names for the device itself

// Where a page that was reached under host finds the gateway of the node,
// which listens on address. A gateway that listens on every address answers
// under the host of the page. One that listens on the node alone is out of
// reach for a page on another machine, which gets no gateway.
export function gatewayURL (address, host) {
  const match = address.match(/^\/ip[46]\/([^/]+)\/tcp\/(\d+)/)
  if (!match || match[2] === '0') return ''
  const [, ip, port] = match
  if (ip === '0.0.0.0' || ip === '::') return `http://${host}:${port}`
  if (LOCAL.test(ip) && !LOCAL.test(host)) return ''
  return `http://${ip.includes(':') ? `[${ip}]` : ip}:${port}`
}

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
  const parts = path.replace(/\/+$/, '').split('/').map(decodeURIComponent)
  path = parts.join('/')
  if (!name && parts.length > 3) name = parts[parts.length - 1]
  return { path, name }
}

// A link to pass on, to /ipfs/CID or to what is in that folder. Through a
// public gateway it opens in any browser, without one it needs a browser or
// a node that knows IPFS.
export function shareLink (gateway, path) {
  const [cid, ...names] = path.split('/').slice(2)
  const inside = names.map((name) => `/${encodeURIComponent(name)}`).join('')
  if (!gateway) return `ipfs://${cid}${inside}`
  // a host name is not case sensitive and its parts end at 63 characters,
  // the gateway redirects every other CID from the path to its host name
  return /^[a-z0-9]{1,63}$/.test(cid)
    ? `https://${cid}.ipfs.${gateway}${inside}`
    : `https://${gateway}/ipfs/${cid}${inside}`
}
