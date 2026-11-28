import { stratify, tree } from 'd3-hierarchy'
import { scaleLinear, scalePoint } from 'd3-scale'
import type { InfographicData, InfographicIcon, InfographicItem, InfographicSeries } from '../ws/protocol'

export type PositionedItem = {
  item: InfographicItem
  x: number
  y: number
  width: number
  height: number
  illustrated?: boolean
  marker?: string
  funnelWidth?: number
}

type Link = { x1: number; y1: number; x2: number; y2: number }

/** Lines of wrapped text with the baseline of the first line. */
export type TextLines = { x: number; y: number; lines: string[]; lineHeight: number }

/** Where an F13 drawing goes. Drawings are always shown whole (scaled to fit), never cropped. */
export type Frame = { x: number; y: number; width: number; height: number }

export type Header = {
  title: TextLines
  description?: TextLines
  hero?: Frame & { iconId: string }
  legend?: { x: number; y: number; series: InfographicSeries; color: number }[]
  bottom: number
}

/** One mark in a chart row: an interval (low–high), a bar from zero, and/or a point. */
export type ChartMark = {
  series?: InfographicSeries
  color: number
  y: number
  x0: number
  x1: number
  interval: boolean
  /** Bar charts: a low–high whisker drawn over the bar. */
  whisker?: [number, number]
  point?: number
  label: string
  labelX: number
}

export type ChartRow = {
  item: InfographicItem
  y: number
  height: number
  label: TextLines
  description?: TextLines
  icon?: Frame
  marks: ChartMark[]
}

export type Chart = {
  plotX0: number
  plotX1: number
  axisY: number
  gridY0: number
  gridY1: number
  ticks: { x: number; label: string }[]
  zero?: number
  rows: ChartRow[]
}

export type MatrixColumn = {
  item: InfographicItem
  x: number
  width: number
  portrait: Frame
  label: TextLines
  description?: TextLines
}

export type MatrixRow = {
  y: number
  height: number
  label: TextLines
  cells: TextLines[]
}

export type Matrix = {
  x: number
  width: number
  headerY: number
  headerHeight: number
  columns: MatrixColumn[]
  rows: MatrixRow[]
}

export type MapPin = { item: InfographicItem; number: number; x: number; y: number; labelX: number; anchor: 'start' | 'end' }

export type MapLegendRow = { item: InfographicItem; number: number; y: number; icon?: Frame; label: TextLines; description?: TextLines }

export type MapTile = { x: number; y: number; url: string }

export type MapView = {
  box: Frame
  tiles: MapTile[]
  pins: MapPin[]
  route?: string
  scale: { x: number; y: number; width: number; label: string }
  legend: MapLegendRow[]
}

export type InfographicLayout = {
  width: number
  height: number
  header: Header
  items: PositionedItem[]
  links: Link[]
  chart?: Chart
  matrix?: Matrix
  map?: MapView
}

export const infographicWidth = 640
export const drawingSize = 132
export const drawingTop = 8
export const illustratedLabelY = drawingTop + drawingSize + 26
/** Two label lines and up to three description lines under each drawing. */
const illustratedHeight = illustratedLabelY + 2 * 20 + 3 * 17 + 10
export const cardIconSize = 80
const padding = 24
const gap = 16
const heroHeight = 260

/** Approximate average glyph widths (em) for the canvas font, used to wrap SVG text. */
const em = { title: 26 * 0.56, label: 16 * 0.54, detail: 14 * 0.53, small: 13 * 0.53 }

export function wrap(text: string | undefined, width: number, glyph: number, maxLines: number): string[] {
  const max = Math.max(4, Math.floor(width / glyph))
  const words = (text ?? '').trim().split(/\s+/).filter(Boolean)
  const lines: string[] = []
  let line = ''
  for (const word of words) {
    if (line && Array.from(`${line} ${word}`).length > max) {
      lines.push(line)
      line = ''
    }
    line = line ? `${line} ${word}` : word
  }
  if (line) lines.push(line)
  const visible = lines.slice(0, maxLines)
  return visible.map((l, i) => {
    const letters = Array.from(l)
    const cut = letters.length > max || (i === maxLines - 1 && lines.length > maxLines)
    return cut ? `${letters.slice(0, max - 1).join('').trimEnd()}…` : l
  })
}

function block(text: string | undefined, x: number, top: number, width: number, glyph: number, size: number, maxLines: number, leading = 1.3): TextLines {
  const lineHeight = Math.round(size * leading)
  return { x, y: top + Math.round(size * 0.95), lines: wrap(text, width, glyph, maxLines), lineHeight }
}

export const blockBottom = (t: TextLines) => t.y + (t.lines.length - 1) * t.lineHeight + t.lineHeight * 0.35

/**
 * Fits a drawing inside maxWidth × maxHeight at its own aspect ratio (known once F13 has
 * drawn it), centred horizontally and vertically in the box, so the frame hugs the image.
 */
function fit(icon: InfographicIcon | undefined, x: number, y: number, maxWidth: number, maxHeight: number, fallbackAspect: number): Frame {
  const aspect = icon?.width && icon?.height ? icon.width / icon.height : fallbackAspect
  const width = Math.min(maxWidth, maxHeight * aspect)
  const height = width / aspect
  return { x: x + (maxWidth - width) / 2, y: y + (maxHeight - height) / 2, width, height }
}

const iconOf = (data: InfographicData, id?: string) => (id ? data.icons.find((icon) => icon.id === id) : undefined)

const numberFormat = new Intl.NumberFormat(undefined, { maximumFractionDigits: 1 })
export const formatNumber = (v: number) => numberFormat.format(v)
const compactFormat = new Intl.NumberFormat(undefined, { notation: 'compact', maximumFractionDigits: 1 })
/** Large magnitudes read as 45K / 1.2M so ticks and value labels stay short. */
const formatterFor = (magnitude: number) => (magnitude >= 10_000 ? (v: number) => compactFormat.format(v) : formatNumber)

function header(data: InfographicData, title: string, width: number): Header {
  const textWidth = width - 2 * padding
  const t = block(title, padding, padding - 2, textWidth, em.title, 26, 3, 1.2)
  let bottom = blockBottom(t)
  let description: TextLines | undefined
  if (data.description) {
    description = block(data.description, padding, bottom + 8, textWidth, em.detail, 14, 4, 1.4)
    bottom = blockBottom(description)
  }
  // The hero is a full-width banner under the title. One F13 could not draw leaves no empty band.
  const heroFailed = data.icons.find((icon) => icon.id === data.hero_icon_id)?.status === 'failed'
  let hero: Header['hero']
  if (data.hero_icon_id && !heroFailed) {
    const icon = iconOf(data, data.hero_icon_id)
    const sized = icon?.width && icon?.height
    const frame = sized
      ? fit(icon, padding, bottom + 18, textWidth, Math.min(heroHeight + 60, textWidth * icon.height! / icon.width!), 1)
      : { x: padding, y: bottom + 18, width: textWidth, height: heroHeight }
    hero = { iconId: data.hero_icon_id, ...frame }
    bottom = hero.y + hero.height
  }
  let legend: Header['legend']
  if (data.series?.length) {
    let x = padding
    const y = bottom + 22
    legend = data.series.map((series, color) => {
      const entry = { x, y, series, color }
      x += 26 + Array.from(series.label).length * em.small + 18
      return entry
    })
    bottom = y + 6
  }
  return { title: t, description, hero, legend, bottom: bottom + 22 }
}

export function positionInfographic(data: InfographicData, title = ''): InfographicLayout {
  if (data.layout === 'bar' || data.layout === 'range') return positionChart(data, title)
  if (data.layout === 'comparison') return positionMatrix(data, title)
  if (data.layout === 'map') return positionMap(data, title)

  const width = infographicWidth
  const head = header(data, title, width)
  const top = head.bottom
  const bodyWidth = width - 2 * padding
  const { items, layout } = data
  const links: Link[] = []

  if (layout === 'hierarchy') {
    const nodeWidth = 184
    const depthGap = nodeWidth + 38
    const hierarchy = stratify<InfographicItem>().parentId((item) => item.parent_id)(items)
    const graph = tree<InfographicItem>().nodeSize([illustratedHeight + gap, depthGap])(hierarchy)
    const nodes = graph.descendants()
    const minY = Math.min(...nodes.map((node) => node.x))
    const positions = nodes.map((node) => ({
      item: node.data,
      x: padding + node.y,
      y: top + node.x - minY,
      width: nodeWidth,
      height: illustratedHeight,
      illustrated: true,
    }))
    for (const { source, target } of graph.links()) {
      links.push({
        x1: padding + source.y + (nodeWidth + drawingSize) / 2 + 8,
        y1: top + source.x - minY + drawingTop + drawingSize / 2,
        x2: padding + target.y + (nodeWidth - drawingSize) / 2 - 8,
        y2: top + target.x - minY + drawingTop + drawingSize / 2,
      })
    }
    const fullWidth = Math.max(width, graph.height * depthGap + nodeWidth + 2 * padding)
    return {
      width: fullWidth,
      header: fullWidth === width ? head : header(data, title, fullWidth),
      height: Math.max(...positions.map((item) => item.y + item.height)) + padding,
      items: positions,
      links,
    }
  }

  if (layout === 'steps' || (layout === 'list' && items.some((item) => item.icon_id))) {
    const columns = Math.min(3, items.length)
    const tileWidth = (bodyWidth - 2 * gap) / 3
    const columnX = scalePoint<number>()
      .domain(Array.from({ length: columns }, (_, i) => i))
      .range([padding + tileWidth / 2, width - padding - tileWidth / 2])
    const positions = items.map((item, i): PositionedItem => {
      const row = Math.floor(i / columns)
      const column = i % columns
      // Reverse every second process row so a turn connects the same columns.
      const reversed = layout === 'steps' && row % 2 === 1
      const center = columns === 1 ? width / 2 : columnX(reversed ? columns - 1 - column : column)!
      return {
        item, x: center - tileWidth / 2, y: top + row * (illustratedHeight + gap),
        width: tileWidth, height: illustratedHeight,
        illustrated: true,
        marker: layout === 'steps' ? String(i + 1) : undefined,
      }
    })
    if (layout === 'steps') {
      for (let i = 1; i < positions.length; i++) {
        const source = positions[i - 1]
        const target = positions[i]
        const sourceCenter = source.x + tileWidth / 2
        const targetCenter = target.x + tileWidth / 2
        const direction = Math.sign(targetCenter - sourceCenter)
        const reach = drawingSize / 2 + 10
        links.push(source.y === target.y ? {
          x1: sourceCenter + direction * reach, y1: source.y + drawingTop + drawingSize / 2,
          x2: targetCenter - direction * reach, y2: target.y + drawingTop + drawingSize / 2,
        } : {
          x1: sourceCenter, y1: source.y + illustratedHeight - 5,
          x2: targetCenter, y2: target.y + drawingTop - 4,
        })
      }
    }
    return { width, header: head, height: positions[positions.length - 1].y + illustratedHeight + padding, items: positions, links }
  }

  const funnel = layout === 'funnel'
  const timeline = layout === 'timeline'
  const columns = layout === 'quadrant' ? 2 : 1
  const indent = timeline ? 44 : 0
  const cardWidth = (bodyWidth - (columns - 1) * gap - indent) / columns
  const cardHeight = funnel ? 122 : items.some((item) => item.icon_id) ? cardIconSize + 28 : 106
  const high = Math.max(0, ...items.map((item) => item.value ?? 0)) || 1
  const funnelScale = scaleLinear([0, high], [0, cardWidth - 32])
  const positions = items.map((item, i): PositionedItem => ({
    item,
    x: padding + indent + (i % columns) * (cardWidth + gap),
    y: top + Math.floor(i / columns) * (cardHeight + gap),
    width: cardWidth,
    height: cardHeight,
    marker: timeline ? '' : undefined,
    funnelWidth: funnel ? funnelScale(item.value ?? 0) : undefined,
  }))
  if (timeline && positions.length > 1) {
    const last = positions[positions.length - 1]
    links.push({ x1: padding + 12, y1: top + 34, x2: padding + 12, y2: last.y + 34 })
  }
  return {
    width,
    header: head,
    height: top + Math.ceil(items.length / columns) * (cardHeight + gap) - gap + padding,
    items: positions,
    links,
  }
}

type Measure = { series?: InfographicSeries; color: number; value?: number; low?: number; high?: number }

function measures(data: InfographicData, item: InfographicItem): Measure[] {
  if (data.series?.length) {
    return data.series.flatMap((series, color) => {
      const v = item.values?.find((value) => value.series === series.id)
      return v ? [{ series, color, value: v.value, low: v.low, high: v.high }] : []
    })
  }
  return [{ color: 0, value: item.value, low: item.low, high: item.high }]
}

/** Horizontal bar / range chart on one shared D3 linear scale with a labelled axis. */
function positionChart(data: InfographicData, title: string): InfographicLayout {
  const width = infographicWidth
  const head = header(data, title, width)
  const lanes = Math.max(1, data.series?.length ?? 0)
  const hasIcons = data.items.some((item) => item.icon_id)
  const iconSize = 60
  const labelWidth = 208
  const plotX0 = padding + labelWidth + 16
  const all = data.items.flatMap((item) => measures(data, item))
  const numbers = all.flatMap((m) => [m.value, m.low, m.high]).filter((v): v is number => v !== undefined)
  const min = Math.min(...numbers)
  const max = Math.max(...numbers)
  const format = formatterFor(Math.max(Math.abs(min), Math.abs(max)))
  // Leave room right of the plot for the longest value label so none overflows the card.
  const longest = Math.max(...all.map((m) => {
    const range = m.low !== undefined && m.high !== undefined ? `${format(m.low)}–${format(m.high)}` : ''
    return Array.from(m.value !== undefined ? `${format(m.value)}  (${range})` : range).length
  }))
  const plotX1 = width - padding - Math.max(48, longest * 7.4 + 14)
  // Bars always start at zero; ranges do too unless every interval sits far from it.
  const fromZero = data.layout === 'bar' || min <= 0 || min < max * 0.5
  const x = scaleLinear([fromZero ? Math.min(0, min) : min, Math.max(fromZero ? 0 : max, max)], [plotX0, plotX1]).nice(5)
  const ticks = x.ticks(5).map((t) => ({ x: x(t), label: format(t) }))
  const axisY = head.bottom + 4
  const laneHeight = 14
  const laneGap = 6
  const rowTop = axisY + 16
  let y = rowTop
  const rows: ChartRow[] = data.items.map((item) => {
    const textX = padding + (hasIcons ? iconSize + 12 : 0)
    const textWidth = padding + labelWidth - textX
    const label = block(item.label, textX, 0, textWidth, em.label, 16, 2, 1.2)
    const description = item.description ? block(item.description, textX, blockBottom(label) + 2, textWidth, em.small, 13, 2, 1.3) : undefined
    const textHeight = blockBottom(description ?? label)
    const marksHeight = lanes * laneHeight + (lanes - 1) * laneGap
    const height = Math.max(hasIcons ? iconSize : 0, textHeight, marksHeight) + 22
    const rowY = y
    y += height
    const marksTop = rowY + (height - marksHeight) / 2
    const marks = measures(data, item).map((m): ChartMark => {
      const lane = data.series?.length ? m.color : 0
      const hasRange = m.low !== undefined && m.high !== undefined && m.high > m.low
      const point = m.value ?? (m.low !== undefined && m.low === m.high ? m.low : undefined)
      // Bars grow from zero to the value (with any range as a whisker); ranges span low–high.
      const interval = hasRange && (data.layout === 'range' || point === undefined)
      const whisker = !interval && hasRange ? [x(m.low!), x(m.high!)] as [number, number] : undefined
      const x0 = interval ? x(m.low!) : data.layout === 'range' ? x(point!) : x(Math.min(0, point!))
      const x1 = interval ? x(m.high!) : data.layout === 'range' ? x(point!) : x(Math.max(0, point!))
      const range = hasRange ? `${format(m.low!)}–${format(m.high!)}` : ''
      const text = interval ? range : whisker ? `${format(point!)}  (${range})` : format(point!)
      const end = Math.max(x1, whisker?.[1] ?? x1)
      return {
        series: m.series,
        color: m.color,
        y: marksTop + lane * (laneHeight + laneGap),
        x0,
        x1,
        interval,
        whisker,
        point: point !== undefined && (interval || x1 - x0 < 1) ? x(point) : undefined,
        label: text,
        labelX: end + (x1 - x0 < 1 ? 14 : 8),
      }
    })
    const shift = (t: TextLines): TextLines => ({ ...t, y: t.y + rowY + Math.max(0, (height - 22 - textHeight) / 2) + 11 })
    return {
      item,
      y: rowY,
      height,
      label: shift(label),
      description: description && shift(description),
      icon: item.icon_id ? { x: padding, y: rowY + (height - iconSize) / 2, width: iconSize, height: iconSize } : undefined,
      marks,
    }
  })
  return {
    width,
    height: y + padding - 6,
    header: head,
    items: [],
    links: [],
    chart: {
      plotX0, plotX1, axisY,
      gridY0: rowTop - 6,
      gridY1: y,
      ticks,
      zero: x.domain()[0] < 0 && x.domain()[1] > 0 ? x(0) : undefined,
      rows,
    },
  }
}

/** Comparison as a matrix: one illustrated column per subject, one row per shared criterion. */
function positionMatrix(data: InfographicData, title: string): InfographicLayout {
  const n = data.items.length
  const criteria: string[] = []
  for (const item of data.items) {
    for (const fact of item.facts ?? []) {
      if (!criteria.includes(fact.label)) criteria.push(fact.label)
    }
  }
  const criterionWidth = criteria.length ? 124 : 0
  const minColumn = 240
  const width = Math.max(infographicWidth, 2 * padding + criterionWidth + n * minColumn)
  const head = header(data, title, width)
  const columnWidth = (width - 2 * padding - criterionWidth) / n
  const x0 = padding + criterionWidth
  const portraitBox = { width: Math.min(300, columnWidth - 16), height: Math.min(230, Math.round(Math.min(300, columnWidth - 16) * 0.8)) }
  // Every portrait keeps its own shape; the band is as tall as the tallest one so labels line up.
  const portraits = data.items.map((item) => fit(iconOf(data, item.icon_id), 0, 0, portraitBox.width, portraitBox.height, 4 / 3))
  const portraitHeight = Math.max(...portraits.map((p) => p.height))
  const headerY = head.bottom
  let headerHeight = 0
  const columns = data.items.map((item, i): MatrixColumn => {
    const x = x0 + i * columnWidth
    const inner = columnWidth - 20
    const p = portraits[i]
    const portrait = { x: x + (columnWidth - p.width) / 2, y: headerY + portraitHeight - p.height, width: p.width, height: p.height }
    const label = block(item.label, x + columnWidth / 2, headerY + portraitHeight + 12, inner, em.label * 1.06, 17, 2, 1.2)
    const description = item.description
      ? block(item.description, x + columnWidth / 2, blockBottom(label) + 4, inner, em.small, 13, criteria.length ? 3 : 6, 1.35)
      : undefined
    headerHeight = Math.max(headerHeight, blockBottom(description ?? label) - headerY + 16)
    return { item, x, width: columnWidth, portrait, label, description }
  })
  let y = headerY + headerHeight
  const rows: MatrixRow[] = criteria.map((criterion) => {
    const label = block(criterion, padding + 4, 0, criterionWidth - 12, em.small * 1.05, 12.5, 3, 1.3)
    const cells = data.items.map((item, i) => {
      const fact = item.facts?.find((f) => f.label === criterion)
      return block(fact?.value ?? '—', x0 + i * columnWidth + columnWidth / 2, 0, columnWidth - 24, em.detail, 14, 4, 1.35)
    })
    const lines = Math.max(label.lines.length, ...cells.map((c) => c.lines.length))
    const height = 20 + lines * Math.round(14 * 1.35)
    // Center each block vertically in its row.
    const place = (t: TextLines): TextLines => ({ ...t, y: t.y + y + (height - (t.lines.length - 1) * t.lineHeight - t.lineHeight) / 2 + 2 })
    const row = { y, height, label: place(label), cells: cells.map(place) }
    y += height
    return row
  })
  return {
    width,
    height: y + padding - (rows.length ? 0 : 8),
    header: head,
    items: [],
    links: [],
    matrix: { x: padding, width: width - 2 * padding, headerY, headerHeight, columns, rows },
  }
}

const tileSize = 256

/** Web Mercator pixel coordinates at zoom z (the projection OpenStreetMap tiles use). */
function mercator(lat: number, lon: number, z: number) {
  const n = tileSize * 2 ** z
  const phi = (Math.max(-85, Math.min(85, lat)) * Math.PI) / 180
  return { x: ((lon + 180) / 360) * n, y: ((1 - Math.log(Math.tan(phi) + 1 / Math.cos(phi)) / Math.PI) / 2) * n }
}

/**
 * Places each item at its real coordinates in Web Mercator over OpenStreetMap tiles, at the
 * closest zoom that fits every place. Pins are numbered in item order, optionally joined as a
 * route, and listed below with their drawings.
 */
function positionMap(data: InfographicData, title: string): InfographicLayout {
  const width = infographicWidth
  const head = header(data, title, width)
  const box: Frame = { x: padding, y: head.bottom, width: width - 2 * padding, height: 400 }
  const margin = 60
  const places = data.items.map((item) => ({ item, lat: item.lat ?? 0, lon: item.lon ?? 0 }))
  let zoom = 17
  for (; zoom > 2; zoom--) {
    const pts = places.map((p) => mercator(p.lat, p.lon, zoom))
    const dx = Math.max(...pts.map((p) => p.x)) - Math.min(...pts.map((p) => p.x))
    const dy = Math.max(...pts.map((p) => p.y)) - Math.min(...pts.map((p) => p.y))
    if (dx <= box.width - 2 * margin && dy <= box.height - 2 * margin) break
  }
  const pts = places.map((p) => mercator(p.lat, p.lon, zoom))
  const cx = (Math.max(...pts.map((p) => p.x)) + Math.min(...pts.map((p) => p.x))) / 2
  const cy = (Math.max(...pts.map((p) => p.y)) + Math.min(...pts.map((p) => p.y))) / 2
  const ox = box.x + box.width / 2 - cx
  const oy = box.y + box.height / 2 - cy
  const pins: MapPin[] = places.map(({ item }, i) => {
    const x = pts[i].x + ox
    const y = pts[i].y + oy
    const right = x < box.x + box.width * 0.62
    return { item, number: i + 1, x, y, labelX: right ? x + 20 : x - 20, anchor: right ? 'start' : 'end' }
  })
  const route = data.route && pins.length > 1 ? pins.map((p, i) => `${i ? 'L' : 'M'}${p.x},${p.y}`).join('') : undefined

  const tiles: MapTile[] = []
  const count = 2 ** zoom
  for (let ty = Math.floor((cy - box.height / 2) / tileSize); ty <= Math.floor((cy + box.height / 2) / tileSize); ty++) {
    for (let tx = Math.floor((cx - box.width / 2) / tileSize); tx <= Math.floor((cx + box.width / 2) / tileSize); tx++) {
      if (ty < 0 || ty >= count) continue
      const wrapped = ((tx % count) + count) % count
      tiles.push({ x: tx * tileSize + ox, y: ty * tileSize + oy, url: `https://tile.openstreetmap.org/${zoom}/${wrapped}/${ty}.png` })
    }
  }

  // Scale bar: the longest round distance that fits in 120 px at the map's latitude.
  const lat0 = places.reduce((sum, p) => sum + p.lat, 0) / places.length
  const metresPerPx = (40_075_016.686 * Math.cos((lat0 * Math.PI) / 180)) / (tileSize * 2 ** zoom)
  const steps = [20, 50, 100, 200, 250, 500, 1000, 2000, 5000, 10_000, 20_000, 50_000, 100_000, 200_000, 500_000, 1_000_000]
  const metres = steps.filter((m) => m / metresPerPx <= 120).pop() ?? steps[0]
  const scaleBar = {
    x: box.x + 16,
    y: box.y + box.height - 18,
    width: metres / metresPerPx,
    label: metres >= 1000 ? `${formatNumber(metres / 1000)} km` : `${metres} m`,
  }

  const hasIcons = data.items.some((item) => item.icon_id)
  const iconSize = 64
  let y = box.y + box.height + 22
  const legend: MapLegendRow[] = pins.map(({ item, number }) => {
    const textX = padding + 40 + (hasIcons ? iconSize + 14 : 0)
    const textWidth = width - padding - textX
    const label = block(item.label, textX, y, textWidth, em.label, 16, 2, 1.2)
    const description = item.description ? block(item.description, textX, blockBottom(label) + 3, textWidth, em.small, 13, 3, 1.35) : undefined
    const height = Math.max(item.icon_id ? iconSize : 28, blockBottom(description ?? label) - y) + 14
    const row: MapLegendRow = {
      item, number, y, label, description,
      icon: item.icon_id ? { x: padding + 40, y, width: iconSize, height: iconSize } : undefined,
    }
    y += height
    return row
  })
  return {
    width,
    height: y + padding - 14,
    header: head,
    items: [],
    links: [],
    map: { box, tiles, pins, route, scale: scaleBar, legend },
  }
}
