import { stratify, tree } from 'd3-hierarchy'
import { scaleLinear } from 'd3-scale'
import type { InfographicData, InfographicItem } from '../ws/protocol'

export type PositionedItem = {
  item: InfographicItem
  x: number
  y: number
  width: number
  height: number
  marker?: string
  bar?: { x: number; width: number; zero: number }
  funnelWidth?: number
}

type Link = { x1: number; y1: number; x2: number; y2: number }

type InfographicLayout = {
  width: number
  height: number
  items: PositionedItem[]
  links: Link[]
}

export const infographicWidth = 640
const padding = 24
const gap = 16

export function positionInfographic(data: InfographicData): InfographicLayout {
  const top = data.description ? 104 : 72
  const width = infographicWidth
  const bodyWidth = width - 2 * padding
  const { items, layout } = data
  const links: Link[] = []

  if (layout === 'hierarchy') {
    const nodeWidth = 232
    const nodeHeight = 106
    const hierarchy = stratify<InfographicItem>().parentId((item) => item.parent_id)(items)
    const graph = tree<InfographicItem>().nodeSize([nodeHeight + gap, nodeWidth + 48])(hierarchy)
    const nodes = graph.descendants()
    const minY = Math.min(...nodes.map((node) => node.x))
    const positions = nodes.map((node) => ({
      item: node.data,
      x: padding + node.y,
      y: top + node.x - minY,
      width: nodeWidth,
      height: nodeHeight,
    }))
    for (const { source, target } of graph.links()) {
      links.push({
        x1: padding + source.y + nodeWidth,
        y1: top + source.x - minY + nodeHeight / 2,
        x2: padding + target.y,
        y2: top + target.x - minY + nodeHeight / 2,
      })
    }
    return {
      width: Math.max(width, graph.height * (nodeWidth + 48) + nodeWidth + 2 * padding),
      height: Math.max(...positions.map((item) => item.y + item.height)) + padding,
      items: positions,
      links,
    }
  }

  const numeric = layout === 'bar' || layout === 'funnel'
  const sequenced = layout === 'steps' || layout === 'timeline'
  const columns = layout === 'quadrant' || layout === 'comparison' ? 2 : 1
  const indent = sequenced ? 44 : 0
  const cardWidth = (bodyWidth - (columns - 1) * gap - indent) / columns
  const cardHeight = numeric ? 122 : 106
  const values = numeric ? items.map((item) => item.value ?? 0) : []
  const magnitude = Math.max(...values.map(Math.abs), 0) || 1
  const low = Math.min(0, ...values) / magnitude
  const high = Math.max(0, ...values) / magnitude
  const bar = scaleLinear([low, high || (low === 0 ? 1 : 0)], [0, cardWidth - 32])
  const funnel = scaleLinear([0, high || 1], [0, cardWidth - 32])
  const positions = items.map((item, i): PositionedItem => {
    const value = (item.value ?? 0) / magnitude
    const x = padding + indent + (i % columns) * (cardWidth + gap)
    const y = top + Math.floor(i / columns) * (cardHeight + gap)
    return {
      item, x, y, width: cardWidth, height: cardHeight,
      marker: sequenced ? (layout === 'steps' ? String(i + 1) : '') : undefined,
      bar: layout === 'bar' ? { x: Math.min(bar(0), bar(value)), width: Math.abs(bar(value) - bar(0)), zero: bar(0) } : undefined,
      funnelWidth: layout === 'funnel' ? funnel(value) : undefined,
    }
  })
  if (sequenced && positions.length > 1) {
    const last = positions[positions.length - 1]
    links.push({ x1: padding + 12, y1: top + 34, x2: padding + 12, y2: last.y + 34 })
  }
  return {
    width,
    height: top + Math.ceil(items.length / columns) * (cardHeight + gap) - gap + padding,
    items: positions,
    links,
  }
}
