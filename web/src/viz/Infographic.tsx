import { useId, useMemo } from 'react'
import type { InfographicData, InfographicIcon, VizStatus } from '../ws/protocol'
import { drawingSize, drawingTop, infographicWidth, positionInfographic } from './infographicLayout'
import './infographic.css'

type Props = {
  title: string
  data?: InfographicData
  status?: VizStatus
  statusDetail?: string
}

function wrapText(text: string, maxLength: number, maxLines: number) {
  const lines: string[] = []
  let line = ''
  for (const word of text.trim().split(/\s+/)) {
    if (line && Array.from(`${line} ${word}`).length > maxLength) {
      lines.push(line)
      line = ''
    }
    line = line ? `${line} ${word}` : word
  }
  if (line) lines.push(line)

  const visible = lines.slice(0, maxLines)
  return visible.map((line, index) => {
    const letters = Array.from(line)
    const truncated = letters.length > maxLength || (index === maxLines - 1 && lines.length > maxLines)
    return truncated ? `${letters.slice(0, maxLength - 1).join('').trimEnd()}…` : line
  })
}

function TextBlock({ text, x, y, className, columns, rows = 1, centered = false }: {
  text: string
  x: number
  y: number
  className: string
  columns: number
  rows?: number
  centered?: boolean
}) {
  return (
    <text x={x} y={y} className={className} textAnchor={centered ? 'middle' : undefined}>
      {wrapText(text, columns, rows).map((line, index) => (
        <tspan key={index} x={x} dy={index === 0 ? 0 : '1.25em'}>{line}</tspan>
      ))}
    </text>
  )
}

function imageURL(value: string) {
  try {
    const url = new URL(value, window.location.href)
    if (url.protocol === 'http:' || url.protocol === 'https:') return url.href
  } catch {
    return undefined
  }
}

function Icon({ icon, x = 16, y = 16, size = 48 }: { icon: InfographicIcon; x?: number; y?: number; size?: number }) {
  const url = icon.status === 'ready' ? imageURL(icon.content_url) : undefined
  if (url) {
    return <image x={x} y={y} width={size} height={size} href={url} aria-label={icon.alt} />
  }
  const failed = icon.status !== 'generating'
  return (
    <g>
      <title>{failed ? (icon.error || 'Drawing failed') : 'Drawing in progress'}</title>
      <rect x={x} y={y} width={size} height={size} rx={9} className="infographic-slot" />
      <text x={x + size / 2} y={y + size / 2} className="infographic-detail" textAnchor="middle" dominantBaseline="middle">{failed ? '×' : '…'}</text>
    </g>
  )
}

export function Infographic({ title, data, status, statusDetail }: Props) {
  const arrow = useId()
  const layout = useMemo(() => data && positionInfographic(data), [data])
  const width = layout?.width ?? infographicWidth
  const footer = layout && status === 'failed' ? 32 : 0
  const height = (layout?.height ?? 108) + footer
  const icons = new Map(data?.icons.map((icon) => [icon.id, icon]))
  const isProcess = data?.layout === 'steps'
  const pendingText = status === 'failed'
    ? statusDetail || 'Infographic generation failed'
    : status === 'generating' ? 'Planning layout…' : 'Infographic data is unavailable'

  return (
    <svg className="infographic" viewBox={`0 0 ${width} ${height}`} role="img" aria-label={title}>
      <title>{title}</title>
      {isProcess && (
        <defs>
          <marker id={arrow} markerWidth={7} markerHeight={7} refX={6} refY={3.5} orient="auto">
            <path d="M0,0 L7,3.5 L0,7 Z" className="infographic-arrow" />
          </marker>
        </defs>
      )}
      <rect width={width} height={height} rx={18} className="infographic-bg" />
      <TextBlock text={title} x={24} y={41} columns={Math.floor((width - 48) / 15)} className="infographic-title" />
      {!layout && <TextBlock text={pendingText} x={24} y={73} columns={76} rows={2} className="infographic-detail" />}
      {data?.description && (
        <TextBlock text={data.description} x={24} y={66} columns={Math.floor((width - 48) / 8)} rows={2} className="infographic-detail" />
      )}
      {layout?.links.map(({ x1, y1, x2, y2 }, index) => (
        <path key={index}
          d={isProcess ? `M${x1},${y1} L${x2},${y2}` : `M${x1},${y1} C${(x1 + x2) / 2},${y1} ${(x1 + x2) / 2},${y2} ${x2},${y2}`}
          markerEnd={isProcess ? `url(#${arrow})` : undefined} className="infographic-link" />
      ))}
      {layout?.items.map(({ item, x, y, width, height, illustrated, marker, bar, funnelWidth }) => {
        const icon = item.icon_id ? icons.get(item.icon_id) : undefined
        if (illustrated) {
          const center = width / 2
          return (
            <g key={item.id} transform={`translate(${x},${y})`} className="infographic-illustrated">
              <title>{[item.label, item.description].filter(Boolean).join('\n')}</title>
              {icon ? <Icon icon={icon} x={center - drawingSize / 2} y={drawingTop} size={drawingSize} /> : (
                <circle cx={center} cy={drawingTop + drawingSize / 2} r={marker ? 30 : 12} className="infographic-slot" />
              )}
              {marker && (
                <g transform={icon ? `translate(${center - drawingSize / 2},${drawingTop + 10})` : `translate(${center},${drawingTop + drawingSize / 2})`}>
                  <circle r={icon ? 11 : 20} className="infographic-accent" />
                  <text textAnchor="middle" dominantBaseline="central" className="infographic-marker">{marker}</text>
                </g>
              )}
              <TextBlock text={item.label} x={center} y={129} columns={Math.floor(width / 8)} rows={2} centered className="infographic-label" />
              {item.description && (
                <TextBlock text={item.description} x={center} y={165} columns={Math.floor(width / 7)} centered className="infographic-detail" />
              )}
            </g>
          )
        }
        const date = data?.layout === 'timeline' ? item.date : undefined
        const textX = icon ? 76 : 16
        const textWidth = width - textX - 16
        return (
          <g key={item.id} transform={`translate(${x},${y})`}>
            <title>{[item.label, item.date, item.description, item.value != null && `${item.value} ${data?.unit ?? ''}`].filter(Boolean).join('\n')}</title>
            {marker !== undefined && (
              <g>
                <circle cx={-32} cy={34} r={marker ? 12 : 6} className="infographic-accent" />
                <text x={-32} y={38} textAnchor="middle" className="infographic-marker">{marker}</text>
              </g>
            )}
            <rect width={width} height={height} rx={12} className="infographic-card" />
            {icon && <Icon icon={icon} />}
            <TextBlock text={item.label} x={textX} y={30} columns={Math.floor(textWidth / 9)} className="infographic-label" />
            {date && <TextBlock text={date} x={textX} y={50} columns={Math.floor(textWidth / 7)} className="infographic-date" />}
            {item.description && (
              <TextBlock text={item.description} x={textX} y={date ? 70 : 53} columns={Math.floor(textWidth / 7)} rows={date || bar || funnelWidth !== undefined ? 2 : 3} className="infographic-detail" />
            )}
            {(bar || funnelWidth !== undefined) && (
              <g transform="translate(16, 100)">
                <rect width={width - 32} height={9} rx={4.5} className="infographic-track" />
                {bar && <rect x={bar.x} width={bar.width} height={9} rx={4.5} className="infographic-accent" />}
                {bar && <line x1={bar.zero} x2={bar.zero} y1={-3} y2={12} className="infographic-link" />}
                {funnelWidth !== undefined && <rect x={(width - 32 - funnelWidth) / 2} width={funnelWidth} height={9} rx={4.5} className="infographic-accent" />}
                <text x={width - 32} y={-7} textAnchor="end" className="infographic-date">{item.value} {data?.unit}</text>
              </g>
            )}
          </g>
        )
      })}
      {footer > 0 && <TextBlock text={statusDetail || 'Infographic generation failed'} x={24} y={height - 18} columns={76} className="infographic-detail" />}
    </svg>
  )
}
