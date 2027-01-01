// The dialog for the metadata of a file or folder: its fields, and what other nodes say.

import { $, el } from './dom.js'

const title = $('metadata-title')
const keywords = $('metadata-keywords')
const source = $('metadata-source')
const license = $('metadata-license')
const custom = $('metadata-custom') // takes a license that the picker does not offer

let filled = {} // the fields before the user changed them

export function fillMetadata ({ Title = '', Keywords = [], Source = '', License = '' }) {
  title.value = Title
  keywords.value = Keywords.join(', ')
  source.value = Source
  license.value = License
  if (license.selectedIndex < 0) license.value = 'custom'
  custom.value = license.value === 'custom' ? License : ''
  showCustom()
  checkKeywords()
  filled = fields()
}

function fields () {
  return {
    title: [title.value],
    keywords: splitKeywords(),
    source: [source.value],
    license: [license.value === 'custom' ? custom.value : license.value]
  }
}

// The fields that the user changed, as the command takes them. An empty value
// clears one.
export function changedMetadata () {
  return Object.entries(fields())
    .filter(([name, values]) => String(values) !== String(filled[name]))
    .flatMap(([name, values]) => (values.length > 0 ? values : ['']).map((value) => [name, value]))
}

// What a node says, in one line. There is none if it says nothing.
export function remark (name, { Title, Keywords = [], Source, License }) {
  const said = [Title, Keywords.join(', '), License, Source && sourceLink(Source)].filter(Boolean)
  if (said.length === 0) return undefined
  const line = el('li')
  line.append(el('b', '', name), ' ', ...said.flatMap((part) => [' · ', part]).slice(1))
  return line
}

// A source that is neither a link nor a DOI stays a text.
function sourceLink (text) {
  const [, doi] = text.match(/^(?:doi:\s*)?(10\.\d{4,9}\/\S+)$/i) ?? []
  if (!doi && !/^https?:\/\//i.test(text)) return text
  const link = el('a', '', text)
  link.href = doi ? `https://doi.org/${doi}` : text
  link.target = '_blank'
  link.rel = 'noopener noreferrer'
  return link
}

function splitKeywords () {
  return keywords.value.split(/[,\n]/).map((word) => word.trim()).filter(Boolean)
}

function checkKeywords () {
  const words = splitKeywords()
  const fine = words.length <= 30 && words.every((word) => word.length <= 60)
  keywords.setCustomValidity(fine ? '' : 'Up to 30 keywords, each up to 60 characters.')
}

function showCustom () {
  custom.hidden = license.value !== 'custom'
}

keywords.oninput = checkKeywords
license.onchange = () => {
  showCustom()
  custom.focus()
}
