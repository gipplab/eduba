// Links to files: reading the ones a user pastes, writing the ones a user copies.

const LOCAL = /^(localhost|.+\.localhost|127(\.\d+){3}|\[?::1\]?)$/ // names for the device itself

const KEY = /^(k51|k2k4r8)[0-9a-z]{50,}$/ // an IPNS name that stands for an Ed25519 or RSA key

// Whether a path is that of a whole live collection.
export function isCollection (path) {
  return path.startsWith('/ipns/') && KEY.test(path.slice('/ipns/'.length))
}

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

// Accepts ipfs://CID, /ipfs/CID, a gateway URL or a bare CID, and the same with
// an IPNS name. The name that is returned is what the link says the file is
// called, which most links do not.
export function parseLink (text) {
  const input = text.trim()
  let path = ''
  let name = ''
  try {
    const url = new URL(input)
    name = url.searchParams.get('filename') || ''
    const subdomain = url.hostname.match(/^([a-z0-9]+)\.(ip[fn]s)\./i)
    if (/^ip[fn]s:$/.test(url.protocol)) path = `/${url.protocol.slice(0, -1)}/${url.host}${url.pathname}`
    else if (/^\/ip[fn]s\//.test(url.pathname)) path = url.pathname
    else if (subdomain) path = `/${subdomain[2]}/${subdomain[1]}${url.pathname}`
  } catch {
    if (/^\/ip[fn]s\/\S+$/.test(input)) path = input
    else if (KEY.test(input)) path = `/ipns/${input}`
    else if (/^[A-Za-z0-9]{40,}$/.test(input)) path = `/ipfs/${input}`
  }
  if (!path) return null
  const parts = path.replace(/\/+$/, '').split('/').map(decodeURIComponent)
  path = parts.join('/')
  if (!name && parts.length > 3) name = parts[parts.length - 1]
  return { path, name }
}

// A link to pass on, to /ipfs/CID, to /ipns/NAME or to what is in that folder.
// Through a public gateway it opens in any browser, without one it needs a
// browser or a node that knows IPFS.
export function shareLink (gateway, path) {
  const [, space, root, ...names] = path.split('/')
  const inside = names.map((name) => `/${encodeURIComponent(name)}`).join('')
  if (!gateway) return `${space}://${root}${inside}`
  // a host name is not case sensitive and its parts end at 63 characters,
  // the gateway redirects every other CID from the path to its host name
  return /^[a-z0-9]{1,63}$/.test(root)
    ? `https://${root}.${space}.${gateway}${inside}`
    : `https://${gateway}/${space}/${root}${inside}`
}
